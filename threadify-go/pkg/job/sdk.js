// Threadify jobs SDK and QuickJS runtime bridge.
//
// Runs inside the Engine's QuickJS sandbox before compiled job code.
// Provides "@threadify/jobs" and exposes __threadifyJobDescribe,
// __threadifyJobStart, and __threadifyJobStatus.
// Keep jobs.d.ts in sync with this API.
(function () {
  "use strict";

  ["Atomics", "SharedArrayBuffer", "WeakRef", "FinalizationRegistry"].forEach(function (name) {
    delete globalThis[name];
  });

  var stringify = JSON.stringify;
  var parse = JSON.parse;
  var MARK = typeof Symbol === "function" ? Symbol("threadify.job") : "__threadifyJob";
  var registeredNames = {};

  function NonRetryableError(message) {
    var err = new Error(message === undefined ? "Non-retryable job error" : String(message));
    err.name = "NonRetryableError";
    err.nonRetryable = true;
    Object.setPrototypeOf(err, NonRetryableError.prototype);
    return err;
  }
  NonRetryableError.prototype = Object.create(Error.prototype);
  NonRetryableError.prototype.constructor = NonRetryableError;
  NonRetryableError.prototype.name = "NonRetryableError";
  NonRetryableError.prototype.nonRetryable = true;

  function parseDurationMs(val, label) {
    if (val === undefined || val === null || val === "") return 0;
    if (typeof val === "number") {
      if (!isFinite(val) || val <= 0) {
        throw new TypeError(label + " must be a positive number of milliseconds or duration string");
      }
      return Math.floor(val);
    }
    if (typeof val !== "string") {
      throw new TypeError(label + " must be a duration string (e.g. \"5m\", \"30s\") or milliseconds");
    }
    var trimmed = val.trim();
    if (!trimmed) return 0;
    var re = /(\d+)(ms|s|m|h|d)/g;
    var total = 0;
    var consumed = 0;
    var m;
    while ((m = re.exec(trimmed)) !== null) {
      if (m.index !== consumed) {
        throw new TypeError('Invalid ' + label + ' duration "' + val + '"');
      }
      consumed = re.lastIndex;
      var n = parseInt(m[1], 10);
      switch (m[2]) {
        case "ms": total += n; break;
        case "s": total += n * 1000; break;
        case "m": total += n * 60 * 1000; break;
        case "h": total += n * 60 * 60 * 1000; break;
        case "d": total += n * 24 * 60 * 60 * 1000; break;
      }
    }
    if (consumed !== trimmed.length || total <= 0) {
      throw new TypeError('Invalid ' + label + ' duration "' + val + '"');
    }
    return total;
  }

  function job(name, options) {
    if (typeof name !== "string" || !name.trim()) {
      throw new TypeError("job() needs a non-empty name");
    }
    name = name.trim();
    if (registeredNames[name]) {
      throw new TypeError('Duplicate job name "' + name + '"');
    }
    if (!options || typeof options !== "object" || Array.isArray(options)) {
      throw new TypeError('Job "' + name + '" needs an options object');
    }
    if (typeof options.run !== "function") {
      throw new TypeError('Job "' + name + '" needs a run(ctx) function');
    }

    var timeoutMs = parseDurationMs(options.timeout, "timeout");
    var retryAttempts = 0;
    var retryBackoffMs = 0;
    if (options.retries !== undefined && options.retries !== null) {
      if (typeof options.retries !== "object" || Array.isArray(options.retries)) {
        throw new TypeError('Job "' + name + '" retries must be an object { attempts?, backoff? }');
      }
      if (options.retries.attempts !== undefined) {
        var att = Number(options.retries.attempts);
        if (!isFinite(att) || att < 1 || Math.floor(att) !== att) {
          throw new TypeError('Job "' + name + '" retries.attempts must be a positive integer');
        }
        retryAttempts = att;
      }
      if (options.retries.backoff !== undefined) {
        retryBackoffMs = parseDurationMs(options.retries.backoff, "retries.backoff");
      }
    }

    registeredNames[name] = true;
    var wf = {
      name: name,
      description: typeof options.description === "string" ? options.description : "",
      timeoutMs: timeoutMs,
      retryAttempts: retryAttempts,
      retryBackoffMs: retryBackoffMs,
      run: options.run
    };
    Object.defineProperty(wf, MARK, { value: true });
    return Object.freeze(wf);
  }

  var sdk = Object.freeze({ job: job, NonRetryableError: NonRetryableError });

  function requireModule(id) {
    if (id === "@threadify/jobs") return sdk;
    throw new Error('Jobs can only import "@threadify/jobs" (tried "' + id + '")');
  }

  function deepFreeze(value) {
    if (value && typeof value === "object" && !Object.isFrozen(value)) {
      Object.freeze(value);
      Object.keys(value).forEach(function (key) { deepFreeze(value[key]); });
    }
    return value;
  }

  function isPlainObject(v) {
    if (!v || typeof v !== "object" || Array.isArray(v)) return false;
    var proto = Object.getPrototypeOf(v);
    return proto === Object.prototype || proto === null;
  }

  function threadView(data) {
    var steps = (data.steps || []).map(deepFreeze);
    var refs = deepFreeze(data.refs || {});
    var rawParentId = data.parentId || refs["linkedThread:parent"];
    var parentId = typeof rawParentId === "string" && rawParentId.trim() ? rawParentId.trim() : null;

    function latest(name) {
      for (var i = steps.length - 1; i >= 0; i--) {
        if (steps[i].name === name) return steps[i];
      }
      return null;
    }

    return Object.freeze({
      id: data.id || "",
      rulebook: data.rulebook || "",
      status: data.status || "",
      startedAt: data.startedAt || "",
      parentId: parentId,
      refs: refs,
      tags: deepFreeze(data.tags || []),
      steps: Object.freeze(steps),
      step: latest,
      stepsNamed: function (name) { return steps.filter(function (s) { return s.name === name; }); },
      has: function (name) { return latest(name) !== null; },
      succeeded: function (name) { var s = latest(name); return s !== null && s.status === "success"; }
    });
  }

  var moduleRecord = { exports: {} };

  function loadedJob() {
    var wf = moduleRecord.exports;
    if (wf && !wf[MARK] && wf["default"]) wf = wf["default"];
    if (!wf || !wf[MARK]) {
      throw new Error("A job file must export a job(...) as its default export");
    }
    return wf;
  }

  function describe() {
    var wf = loadedJob();
    return stringify({
      name: wf.name,
      description: wf.description,
      timeoutMs: wf.timeoutMs || 0,
      retryAttempts: wf.retryAttempts || 0,
      retryBackoffMs: wf.retryBackoffMs || 0
    });
  }

  var runState = { done: false, error: "", retryable: true, hasOutput: false, output: null };

  function startRun(inputJson) {
    runState = { done: false, error: "", retryable: true, hasOutput: false, output: null };
    var input = parse(inputJson);
    var wf = loadedJob();
    var stepSeq = 0;
    var currentStep = null;
    var runId = String(input.runId || "");
    var runInfo = Object.freeze({
      id: runId,
      attempt: Number(input.attempt || 1),
      version: input.version !== undefined && input.version !== null ? String(input.version) : "0"
    });

    var ctx = Object.freeze({
      runId: runId,
      run: runInfo,
      input: deepFreeze(input.input || {}),
      trigger: deepFreeze(input.trigger || { rulebook: "", rulebookVersion: 0, rule: "", triggerType: "", eventId: "" }),
      thread: threadView(input.thread || {}),
      secret: function (name) {
        if (typeof name !== "string" || !name.trim()) return undefined;
        if (typeof globalThis.__threadifyWfSecret !== "function") return undefined;
        var raw = globalThis.__threadifyWfSecret(name.trim());
        if (raw === null || raw === undefined || raw === "") return undefined;
        var parsed = parse(raw);
        return parsed.found ? parsed.value : undefined;
      },
      http: async function (url, options) {
        if (!currentStep) {
          throw new Error("ctx.http() must only be called inside ctx.step(...)");
        }
        if (typeof url !== "string" || !url.trim()) {
          throw new TypeError("ctx.http(url, options) requires a URL string");
        }
        var raw = globalThis.__threadifyWfHttp(stringify({
          seq: currentStep.seq,
          stepName: currentStep.name,
          url: url.trim(),
          options: options || {}
        }));
        var res = parse(raw);
        if (res.error) {
          throw new Error(res.error);
        }
        return Object.freeze({
          ok: Boolean(res.ok),
          status: Number(res.status || 0),
          headers: deepFreeze(res.headers || {}),
          data: res.data === undefined ? null : res.data,
          text: String(res.text || "")
        });
      },
      fused: async function (operation, opInput, options) {
        if (!currentStep) {
          throw new Error("ctx.fused() must only be called inside ctx.step(...)");
        }
        if (typeof operation !== "string" || !operation.trim()) {
          throw new TypeError("ctx.fused(operation, input, options) requires a non-empty operation name");
        }
        var callIdx = currentStep.fusedIdx++;
        var raw = globalThis.__threadifyWfFused(stringify({
          seq: currentStep.seq,
          stepName: currentStep.name,
          callIdx: callIdx,
          operation: operation.trim(),
          input: opInput === undefined || opInput === null ? {} : opInput,
          options: options || {}
        }));
        var res = parse(raw);
        if (res.error) {
          throw new Error(res.error);
        }
        var out = {
          ok: Boolean(res.ok),
          status: Number(res.status || 0),
          data: res.data === undefined ? null : deepFreeze(res.data)
        };
        if (res.kind) {
          out.kind = String(res.kind);
        }
        return Object.freeze(out);
      },
      nango: async function (action, actionInput, options) {
        if (!currentStep) throw new Error("ctx.nango() must only be called inside ctx.step(...)");
        if (typeof action !== "string" || !action.trim()) throw new TypeError("ctx.nango() requires an action name");
        var res = parse(globalThis.__threadifyWfNango(stringify({
          seq: currentStep.seq, stepName: currentStep.name, action: action.trim(),
          input: actionInput === undefined ? {} : actionInput, options: options || {}
        })));
        if (res.error) throw new Error(res.error);
        return Object.freeze({ ok: Boolean(res.ok), status: Number(res.status || 0), data: deepFreeze(res.data) });
      },
      step: async function (name, fn, options) {
        if (typeof name !== "string" || !name.trim()) {
          throw new TypeError("ctx.step(name, fn) requires a non-empty step name");
        }
        if (typeof fn !== "function") {
          throw new TypeError('ctx.step("' + name + '", fn) requires a callback function');
        }
        name = name.trim();
        var seq = ++stepSeq;
        var loadedRaw = globalThis.__threadifyWfStepLoad(stringify({ seq: seq, name: name }));
        var loaded = parse(loadedRaw);
        if (loaded.error) {
          throw new Error(loaded.error);
        }
        if (loaded.hit) {
          return loaded.result;
        }

        var prevStep = currentStep;
        currentStep = { seq: seq, name: name, fusedIdx: 0 };
        var res;
        try {
          res = await fn();
        } finally {
          currentStep = prevStep;
        }

        var normalizedRes = res === undefined ? null : parse(stringify(res));
        var hasCustomContext = Boolean(options && typeof options.context === "function");
        var contextVal;
        var wrappedResult = false;
        if (hasCustomContext) {
          var custom = options.context(normalizedRes);
          if (custom === undefined || custom === null) {
            contextVal = { ok: true };
          } else if (!isPlainObject(custom)) {
            throw new TypeError('ctx.step("' + name + '") options.context() must return a plain object');
          } else {
            contextVal = parse(stringify(custom));
          }
        } else if (res === undefined) {
          contextVal = { ok: true };
          wrappedResult = true;
        } else if (isPlainObject(normalizedRes)) {
          contextVal = normalizedRes;
        } else {
          contextVal = { result: normalizedRes };
          wrappedResult = true;
        }

        var refsVal = null;
        if (options && typeof options.refs === "function") {
          var r = options.refs(normalizedRes);
          if (r !== undefined && r !== null) {
            if (!isPlainObject(r)) {
              throw new TypeError('ctx.step("' + name + '") options.refs() must return a string map');
            }
            refsVal = {};
            Object.keys(r).forEach(function (k) {
              var trimmedKey = String(k).trim();
              if (!trimmedKey || r[k] === undefined || r[k] === null) {
                return;
              }
              var lowerKey = trimmedKey.toLowerCase();
              if (lowerKey.indexOf("threadify.") === 0 || lowerKey.indexOf("linkedthread:") === 0) {
                throw new Error(
                  'ctx.step("' +
                    name +
                    '") options.refs() cannot set reserved ref "' +
                    trimmedKey +
                    '" (prefixes "threadify." and "linkedThread:" are reserved)'
                );
              }
              refsVal[trimmedKey] = String(r[k]);
            });
          }
        }

        var privateKeys = null;
        if (options && Array.isArray(options.privateKeys)) {
          privateKeys = options.privateKeys.map(function (k) { return String(k); });
        }

        var saveRaw = globalThis.__threadifyWfStepSave(stringify({
          seq: seq,
          name: name,
          result: normalizedRes,
          context: contextVal,
          refs: refsVal,
          privateKeys: privateKeys,
          wrappedResult: wrappedResult,
          hasCustomContext: hasCustomContext
        }));
        var saved = parse(saveRaw);
        if (saved.error) {
          throw new Error(saved.error);
        }
        return normalizedRes;
      }
    });

    Promise.resolve()
      .then(function () { return wf.run(ctx); })
      .then(function (out) {
        if (out === undefined) {
          runState = { done: true, error: "", retryable: true, hasOutput: false, output: null };
          return;
        }
        var normalized;
        try {
          normalized = parse(stringify(out));
        } catch (serErr) {
          runState = {
            done: true,
            error: "Job return value must be plain JSON: " + String(serErr && serErr.message ? serErr.message : serErr),
            retryable: false,
            hasOutput: false,
            output: null
          };
          return;
        }
        runState = { done: true, error: "", retryable: true, hasOutput: true, output: normalized };
      }, function (err) {
        var nonRetryable = Boolean(err && (err.nonRetryable === true || err.name === "NonRetryableError"));
        runState = {
          done: true,
          error: String(err && err.message ? err.message : err),
          retryable: !nonRetryable,
          hasOutput: false,
          output: null
        };
      });
  }

  function status() {
    return stringify(runState);
  }

  function fixed(name, value) {
    Object.defineProperty(globalThis, name, { value: value, writable: false, configurable: false, enumerable: false });
  }
  fixed("__threadifyModule", moduleRecord);
  fixed("__threadifyRequire", requireModule);
  fixed("__threadifyJobDescribe", describe);
  fixed("__threadifyJobStart", startRun);
  fixed("__threadifyJobStatus", status);
})();
