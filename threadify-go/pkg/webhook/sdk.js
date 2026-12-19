// Threadify webhooks SDK and QuickJS runtime bridge (`@threadify/webhooks`).
//
// Runs inside the Engine's QuickJS sandbox before compiled webhook handler code.
// Enforces explicit `<service>.<event>` server-side subscriptions and non-null step outputs
// (no wildcards and no client-side event dropping).
(function () {
  "use strict";

  ["Atomics", "SharedArrayBuffer", "WeakRef", "FinalizationRegistry"].forEach(function (name) {
    delete globalThis[name];
  });

  var stringify = JSON.stringify;
  var parse = JSON.parse;
  var MARK = typeof Symbol === "function" ? Symbol("threadify.webhook") : "__threadifyWebhook";
  var registeredNames = {};

  function normalizeEventPath(raw, handlerName) {
    if (typeof raw !== "string" || !raw.trim()) {
      throw new TypeError('Webhook "' + handlerName + '" on[] entries must be non-empty "<service>.<event>" strings');
    }
    var trimmed = raw.trim();
    if (trimmed.indexOf("*") !== -1) {
      throw new TypeError(
        'Webhook "' +
          handlerName +
          '" cannot subscribe to wildcard "' +
          trimmed +
          '"; list explicit "<service>.<event>" paths so Fused filters server-side'
      );
    }
    var dot = trimmed.indexOf(".");
    if (dot <= 0 || dot === trimmed.length - 1) {
      throw new TypeError(
        'Webhook "' + handlerName + '" event "' + trimmed + '" must be formatted as "<service>.<event>"'
      );
    }
    var svc = trimmed.slice(0, dot).trim();
    var ev = trimmed.slice(dot + 1).trim();
    if (!svc || !ev) {
      throw new TypeError(
        'Webhook "' + handlerName + '" event "' + trimmed + '" must be formatted as "<service>.<event>"'
      );
    }
    return svc + "." + ev;
  }

  function webhook(name, options) {
    if (typeof name !== "string" || !name.trim()) {
      throw new TypeError("webhook() needs a non-empty name");
    }
    name = name.trim();
    if (registeredNames[name]) {
      throw new TypeError('Duplicate webhook handler name "' + name + '"');
    }
    if (!options || typeof options !== "object" || Array.isArray(options)) {
      throw new TypeError('Webhook "' + name + '" needs an options object');
    }
    if (typeof options.handle !== "function") {
      throw new TypeError('Webhook "' + name + '" needs a handle(event) function');
    }

    var rawOn = Array.isArray(options.on) ? options.on : options.on !== undefined ? [options.on] : [];
    if (rawOn.length === 0) {
      throw new TypeError('Webhook "' + name + '" needs at least one "<service>.<event>" in on');
    }
    var seen = {};
    var events = [];
    for (var i = 0; i < rawOn.length; i++) {
      var norm = normalizeEventPath(rawOn[i], name);
      var lower = norm.toLowerCase();
      if (!seen[lower]) {
        seen[lower] = true;
        events.push(norm);
      }
    }

    registeredNames[name] = true;
    var def = {
      name: name,
      description: typeof options.description === "string" ? options.description : "",
      events: Object.freeze(events),
      handle: options.handle
    };
    Object.defineProperty(def, MARK, { value: true });
    return Object.freeze(def);
  }

  var sdk = Object.freeze({ webhook: webhook });

  function requireModule(id) {
    if (id === "@threadify/webhooks") return sdk;
    throw new Error('Webhook handlers can only import "@threadify/webhooks" (tried "' + id + '")');
  }

  function deepFreeze(value) {
    if (value && typeof value === "object" && !Object.isFrozen(value)) {
      Object.freeze(value);
      Object.keys(value).forEach(function (key) {
        deepFreeze(value[key]);
      });
    }
    return value;
  }

  function isPlainObject(v) {
    if (!v || typeof v !== "object" || Array.isArray(v)) return false;
    var proto = Object.getPrototypeOf(v);
    return proto === Object.prototype || proto === null;
  }

  var moduleRecord = { exports: {} };

  function loadedWebhook() {
    var wh = moduleRecord.exports;
    if (wh && !wh[MARK] && wh["default"]) wh = wh["default"];
    if (!wh || !wh[MARK]) {
      throw new Error("A webhook file must export webhook(...) as its default export");
    }
    return wh;
  }

  function describe() {
    var wh = loadedWebhook();
    return stringify({
      name: wh.name,
      description: wh.description,
      events: wh.events
    });
  }

  function validateOutput(whName, out) {
    if (out === null || out === undefined) {
      throw new Error(
        'Webhook "' +
          whName +
          '" returned ' +
          String(out) +
          '; return { step, ... } to record the event, or { skip: "why" } to ignore it on purpose'
      );
    }
    if (typeof out.then === "function") {
      throw new Error('Webhook "' + whName + '" handle(event) must be synchronous and must not return a Promise');
    }
    if (!isPlainObject(out)) {
      throw new TypeError('Webhook "' + whName + '" handle(event) must return a plain object');
    }
    if (out.skip !== undefined) {
      if (typeof out.skip !== "string" || !out.skip.trim()) {
        throw new TypeError('Webhook "' + whName + '" skip must be a non-empty reason');
      }
      if (out.step !== undefined) {
        throw new TypeError('Webhook "' + whName + '" result cannot set both skip and step');
      }
      return { skip: out.skip.trim().slice(0, 500) };
    }
    if (typeof out.step !== "string" || !out.step.trim()) {
      throw new TypeError('Webhook "' + whName + '" result requires a non-empty step string');
    }
    var status = out.status === undefined ? "success" : String(out.status).trim().toLowerCase();
    if (status !== "success" && status !== "failed" && status !== "error" && status !== "in_progress") {
      throw new TypeError(
        'Webhook "' + whName + '" status must be "success", "failed", "error", or "in_progress"'
      );
    }

    var threadOut = { refKey: "", value: "", rulebook: "", label: "" };
    if (out.thread !== undefined && out.thread !== null) {
      if (!isPlainObject(out.thread)) {
        throw new TypeError('Webhook "' + whName + '" thread must be an object');
      }
      if (typeof out.thread.rulebook === "string") {
        threadOut.rulebook = out.thread.rulebook.trim();
      }
      if (typeof out.thread.label === "string") {
        threadOut.label = out.thread.label.trim();
      }
      var hasRef = typeof out.thread.ref === "string" && out.thread.ref.trim() !== "";
      var hasKey = typeof out.thread.key === "string" && out.thread.key.trim() !== "";
      if (hasRef && hasKey) {
        throw new TypeError('Webhook "' + whName + '" thread cannot specify both ref and key');
      }
      if (hasRef) {
        var refVal =
          out.thread.value === undefined || out.thread.value === null ? "" : String(out.thread.value).trim();
        if (!refVal) {
          throw new TypeError(
            'Webhook "' + whName + '" thread.value is empty; when the payload has no ID, return { skip: "why" } or leave out thread to start a new one'
          );
        }
        threadOut.refKey = out.thread.ref.trim();
        threadOut.value = refVal;
      } else if (hasKey) {
        threadOut.refKey = "threadify.thread_key";
        threadOut.value = out.thread.key.trim();
      }
    }

    var ctxOut = {};
    if (out.context !== undefined && out.context !== null) {
      if (!isPlainObject(out.context)) {
        throw new TypeError('Webhook "' + whName + '" context must be a plain object');
      }
      var keys = Object.keys(out.context);
      for (var i = 0; i < keys.length; i++) {
        var k = keys[i];
        var v = out.context[k];
        if (v === undefined || v === null) continue;
        if (typeof v === "string") {
          ctxOut[k] = v;
        } else {
          ctxOut[k] = stringify(v);
        }
      }
    }

    var refsOut = {};
    if (out.refs !== undefined && out.refs !== null) {
      if (!isPlainObject(out.refs)) {
        throw new TypeError('Webhook "' + whName + '" refs must be a plain object');
      }
      var rKeys = Object.keys(out.refs);
      for (var j = 0; j < rKeys.length; j++) {
        var rk = rKeys[j].trim();
        var rv = out.refs[rKeys[j]];
        if (!rk || rv === undefined || rv === null) continue;
        var lowerRk = rk.toLowerCase();
        if (lowerRk.indexOf("threadify.") === 0 || lowerRk.indexOf("linkedthread:") === 0) {
          throw new Error(
            'Webhook "' +
              whName +
              '" refs cannot set reserved ref "' +
              rk +
              '" (prefixes "threadify." and "linkedThread:" are reserved)'
          );
        }
        var rvStr = String(rv).trim();
        if (rvStr !== "") {
          refsOut[rk] = rvStr;
        }
      }
    }

    return {
      step: out.step.trim(),
      status: status,
      thread: threadOut,
      context: ctxOut,
      refs: refsOut,
      hasExplicitContext: out.context !== undefined && out.context !== null
    };
  }

  function handleEvent(inputJson) {
    var wh = loadedWebhook();
    var input = parse(inputJson);
    var evObj = deepFreeze({
      id: String(input.id || ""),
      name: String(input.name || ""),
      service: String(input.service || ""),
      event: String(input.event || ""),
      body: input.body && typeof input.body === "object" ? input.body : {},
      headers: input.headers && typeof input.headers === "object" ? input.headers : {},
      raw: input.raw && typeof input.raw === "object" ? input.raw : {}
    });
    var result = wh.handle(evObj);
    return stringify(validateOutput(wh.name, result));
  }

  Object.defineProperty(globalThis, "__threadifyWebhookModule", { value: moduleRecord });
  Object.defineProperty(globalThis, "__threadifyWebhookRequire", { value: requireModule });
  Object.defineProperty(globalThis, "__threadifyWebhookDescribe", { value: describe });
  Object.defineProperty(globalThis, "__threadifyWebhookHandle", { value: handleEvent });
})();
