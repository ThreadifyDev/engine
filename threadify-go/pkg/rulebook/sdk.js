// Threadify rules SDK and evaluator.
//
// This file runs inside the engine's QuickJS sandbox before a rulebook's code.
// It locks down anything that would make verdicts unrepeatable, provides the
// `@threadify/rules` module that rulebooks import, and exposes the two entry
// points the engine calls: __threadifyPrepare and __threadifyRunRule.
// rules.d.ts describes the same API for editors; keep them in step.
(function () {
  "use strict";

  // Nothing outside the rulebook: drop shared memory and GC-dependent objects.
  ["Atomics", "SharedArrayBuffer", "WeakRef", "FinalizationRegistry"].forEach(function (name) {
    delete globalThis[name];
  });

  // No clock: verdicts must be the same every time a thread is judged.
  var RealDate = Date;
  function noClock() {
    throw new Error("The clock isn't available in rules. Use step times (step.at) instead.");
  }
  function SafeDate() {
    if (!new.target || arguments.length === 0) noClock();
    return Reflect.construct(RealDate, arguments, new.target);
  }
  SafeDate.prototype = RealDate.prototype;
  SafeDate.parse = RealDate.parse;
  SafeDate.UTC = RealDate.UTC;
  SafeDate.now = noClock;
  Object.defineProperty(RealDate.prototype, "constructor", { value: SafeDate });
  globalThis.Date = SafeDate;
  Math.random = function () {
    throw new Error("Math.random isn't available in rules: verdicts must be repeatable.");
  };
  Object.freeze(Math);

  var stringify = JSON.stringify;
  var parse = JSON.parse;
  var SEVERITIES = ["critical", "major", "minor", "warning", "info"];
  var MIN_AFTER_MS = 100;
  var MAX_AFTER_MS = 7 * 24 * 60 * 60 * 1000;
  var UNIT_MS = { ms: 1, s: 1000, m: 60 * 1000, h: 60 * 60 * 1000, d: 24 * 60 * 60 * 1000 };
  var MARK = typeof Symbol === "function" ? Symbol("threadify.rulebook") : "__threadifyRulebook";
  // Events a rule can run on. They're the SDK's thread.completed / thread.cancelled
  // with a "$", so they can't be mistaken for step names: names starting with "$"
  // in `on` are always events, never steps.
  var THREAD_EVENTS = ["$thread.started", "$thread.completed", "$thread.cancelled", "$thread.closed", "$thread.*"];
  // Run outcomes: a run triggered by ctx.triggerStep(...) on this
  // thread finished for good (completed, or failed after its last retry).
  var JOB_EVENTS = ["$job.completed", "$job.failed", "$job.*"];
  var ON_EVENTS = THREAD_EVENTS.concat(JOB_EVENTS);
  var CLOSE_STATUSES = ["closed", "completed", "cancelled"];
  var MAX_TRIGGERS_PER_RULE = 16;

  // Built-in enums for rulebook step-scope configuration. Prefixed with "$threadify."
  // so they can never collide with user step names.
  var STEP_ALLOW_ALL = "$threadify.all";
  var STEP_ALLOW_DECLARED = "$threadify.declared";
  var STEP_ALLOW_LIST = "$threadify.list";
  var UNKNOWN_STEP_DENY = "$threadify.deny";
  var UNKNOWN_STEP_IGNORE = "$threadify.ignore";
  var NEXT_STEP_GUIDED = "$threadify.guided";
  var NEXT_STEP_STRICT = "$threadify.strict";

  var threadify = Object.freeze({
    ALL: STEP_ALLOW_ALL,
    DECLARED: STEP_ALLOW_DECLARED,
    DENY: UNKNOWN_STEP_DENY,
    IGNORE: UNKNOWN_STEP_IGNORE,
    GUIDED: NEXT_STEP_GUIDED,
    STRICT: NEXT_STEP_STRICT
  });

  // Non-backtracking glob matcher supporting '*' (zero or more chars) and '?' (one char).
  function matchGlob(pattern, value) {
    if (pattern === value) return true;
    if (pattern === "*") return true;
    var pi = 0, vi = 0, starIdx = -1, matchIdx = 0;
    var plen = pattern.length, vlen = value.length;
    while (vi < vlen) {
      if (pi < plen && (pattern.charAt(pi) === "?" || pattern.charAt(pi) === value.charAt(vi))) {
        pi++;
        vi++;
      } else if (pi < plen && pattern.charAt(pi) === "*") {
        starIdx = pi;
        matchIdx = vi;
        pi++;
      } else if (starIdx !== -1) {
        pi = starIdx + 1;
        matchIdx++;
        vi = matchIdx;
      } else {
        return false;
      }
    }
    while (pi < plen && pattern.charAt(pi) === "*") pi++;
    return pi === plen;
  }

  function matchAnyPattern(patterns, value) {
    for (var i = 0; i < patterns.length; i++) {
      if (matchGlob(patterns[i], value)) return true;
    }
    return false;
  }

  function parseStepPatterns(raw, field, bookName) {
    if (raw === undefined || raw === null) return [];
    if (!Array.isArray(raw)) {
      throw new TypeError('Rulebook "' + bookName + '": ' + field + " must be an array of step names or glob patterns");
    }
    var seen = {};
    var out = [];
    raw.forEach(function (item) {
      if (typeof item !== "string" || !item.trim()) {
        throw new TypeError('Rulebook "' + bookName + '": ' + field + " entries must be non-empty strings");
      }
      var trimmed = item.trim();
      if (trimmed.charAt(0) === "$") {
        throw new TypeError('Rulebook "' + bookName + '": ' + field + ' cannot contain event or internal names ("' + trimmed + '")');
      }
      if (!seen[trimmed]) {
        seen[trimmed] = true;
        out.push(trimmed);
      }
    });
    return out;
  }

  function parseStepsScope(raw, bookName) {
    if (raw === undefined || raw === null) return null;
    if (!isPlainObject(raw)) {
      throw new TypeError('Rulebook "' + bookName + '": steps must be an object ({ allow?, ignore?, onUnknown? })');
    }
    var allowMode = STEP_ALLOW_ALL;
    var allow = [];
    if (raw.allow !== undefined && raw.allow !== null) {
      if (raw.allow === STEP_ALLOW_ALL) {
        allowMode = STEP_ALLOW_ALL;
      } else if (raw.allow === STEP_ALLOW_DECLARED) {
        allowMode = STEP_ALLOW_DECLARED;
      } else if (Array.isArray(raw.allow)) {
        allowMode = STEP_ALLOW_LIST;
        allow = parseStepPatterns(raw.allow, "steps.allow", bookName);
      } else {
        throw new TypeError(
          'Rulebook "' + bookName + '": steps.allow must be threadify.ALL, threadify.DECLARED, or an array of step patterns'
        );
      }
    }
    var ignore = parseStepPatterns(raw.ignore, "steps.ignore", bookName);
    var onUnknown = allowMode === STEP_ALLOW_ALL ? UNKNOWN_STEP_IGNORE : UNKNOWN_STEP_DENY;
    if (raw.onUnknown !== undefined && raw.onUnknown !== null) {
      if (raw.onUnknown !== UNKNOWN_STEP_DENY && raw.onUnknown !== UNKNOWN_STEP_IGNORE) {
        throw new TypeError(
          'Rulebook "' + bookName + '": steps.onUnknown must be threadify.DENY or threadify.IGNORE'
        );
      }
      onUnknown = raw.onUnknown;
    }
    var scope = {
      allowMode: allowMode,
      onUnknown: onUnknown
    };
    if (allow.length > 0) scope.allow = Object.freeze(allow);
    if (ignore.length > 0) scope.ignore = Object.freeze(ignore);
    return Object.freeze(scope);
  }

  function isPlainObject(v) {
    if (!v || typeof v !== "object" || Array.isArray(v)) return false;
    var proto = Object.getPrototypeOf(v);
    return proto === Object.prototype || proto === null;
  }

  function extractRuleTriggers(fn) {
    var src = "";
    try { src = String(fn || ""); } catch (_) { return []; }
    // Strip // and /* */ comments while preserving string literals.
    var stripped = src.replace(/("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`)|\/\/[^\n]*|\/\*[\s\S]*?\*\//g, function (m, lit) {
      return lit || " ";
    });
    var re = /(?:^|[^\w$.])(?:[\w$]+\.)?triggerStep\s*\(\s*["']([^"']+)["']/g;
    var out = [];
    var seen = {};
    var m;
    while ((m = re.exec(stripped)) !== null) {
      var name = m[1].trim();
      if (name && !seen[name]) {
        seen[name] = true;
        out.push(name);
      }
    }
    return out;
  }

  function extractRuleNextTargets(fn) {
    var src = "";
    try { src = String(fn || ""); } catch (_) { return []; }
    var stripped = src.replace(/("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`)|\/\/[^\n]*|\/\*[\s\S]*?\*\//g, function (m, lit) {
      return lit || " ";
    });
    var re = /(?:^|[^\w$.])(?:[\w$]+\.)?next\s*\(\s*(?:(["'])([^"']+)\1|\[([^\]]+)\])(?:\s*,\s*(\{[^}]*\}))?/g;
    var out = [];
    var seen = {};
    var m;
    while ((m = re.exec(stripped)) !== null) {
      var steps = [];
      if (m[2] !== undefined) {
        var single = m[2].trim();
        if (single && single.charAt(0) !== "$") steps.push(single);
      } else if (m[3] !== undefined) {
        var itemRe = /(["'])([^"']+)\1/g;
        var im;
        while ((im = itemRe.exec(m[3])) !== null) {
          var s = im[2].trim();
          if (s && s.charAt(0) !== "$" && steps.indexOf(s) < 0) steps.push(s);
        }
      }
      if (!steps.length) continue;
      var mode = NEXT_STEP_GUIDED;
      if (m[4] && /mode\s*:\s*(?:[\w$]+\.STRICT|["']\$threadify\.strict["'])/.test(m[4])) {
        mode = NEXT_STEP_STRICT;
      }
      var key = mode + "\x00" + steps.join("\x00");
      if (!seen[key]) {
        seen[key] = true;
        out.push(Object.freeze({ steps: Object.freeze(steps), mode: mode }));
      }
    }
    return out;
  }

  function extractRuleStepReferences(fn) {
    // These are possible reads, including optional and conditional lookups.
    // They describe references only, never mandatory prerequisites.
    var src = "";
    try { src = String(fn || ""); } catch (_) { return []; }
    var stripped = src.replace(/("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`)|\/\/[^\n]*|\/\*[\s\S]*?\*\//g, function (m, lit) {
      return lit || " ";
    });
    var re = /(?:^|[^\w$.])(?:[\w$]+\.)?(?:has|succeeded|step|stepsNamed|stepsMatching)\s*\(\s*(["'])([^"']+)\1/g;
    var out = [];
    var seen = {};
    var m;
    while ((m = re.exec(stripped)) !== null) {
      var name = m[2].trim();
      if (name && name !== "*" && name.charAt(0) !== "$" && !seen[name]) {
        seen[name] = true;
        out.push(name);
      }
    }
    return out;
  }

  function parseDuration(raw, label) {
    if (typeof raw !== "string" || !raw.trim()) {
      throw new TypeError(label + ' duration must be a string like "30s", "5m", "2h" or "1d"');
    }
    var trimmed = raw.trim();
    var token = /([0-9]+)(ms|s|m|h|d)/g;
    var match, total = 0, consumed = 0;
    while ((match = token.exec(trimmed)) !== null) {
      if (match.index !== consumed) break;
      consumed += match[0].length;
      total += Number(match[1]) * UNIT_MS[match[2]];
    }
    if (consumed !== trimmed.length || !Number.isFinite(total) || total <= 0) {
      throw new TypeError(label + ': invalid duration "' + trimmed + '" (use ms, s, m, h or d, e.g. "15m" or "1h30m")');
    }
    if (total < MIN_AFTER_MS || total > MAX_AFTER_MS) {
      throw new TypeError(label + ': duration must be between 100ms and 7d');
    }
    return { wait: trimmed, waitMs: total };
  }

  function parseAfter(raw, ruleName) {
    if (raw === undefined || raw === null) return null;
    if (typeof raw === "string") {
      var d = parseDuration(raw, 'Rule "' + ruleName + '": after');
      return Object.freeze({ steps: Object.freeze([]), stepStatus: "", wait: d.wait, waitMs: d.waitMs });
    }
    if (typeof raw !== "object" || Array.isArray(raw)) {
      throw new TypeError('Rule "' + ruleName + '": after must be a duration string or { step?, status?, wait }');
    }
    var dur = parseDuration(raw.wait, 'Rule "' + ruleName + '": after');
    var steps = list(raw.step, "after.step", ruleName);
    var stepStatus = "";
    if (steps.length > 0) {
      if (raw.status === undefined || raw.status === null || raw.status === "") {
        stepStatus = "success";
      } else if (typeof raw.status === "string" && raw.status.trim()) {
        stepStatus = raw.status.trim();
      } else {
        throw new TypeError('Rule "' + ruleName + '": after.status must be a non-empty string');
      }
    } else if (raw.status !== undefined && raw.status !== null && raw.status !== "") {
      throw new TypeError('Rule "' + ruleName + '": after.status requires after.step');
    }
    return Object.freeze({ steps: Object.freeze(steps), stepStatus: stepStatus, wait: dur.wait, waitMs: dur.waitMs });
  }

  function list(value, field, ruleName) {
    if (value === undefined || value === null) return [];
    var items = Array.isArray(value) ? value.slice() : [value];
    items.forEach(function (item) {
      if (typeof item !== "string" || !item.trim()) {
        throw new TypeError('Rule "' + ruleName + '": ' + field + " must be a step name or a list of step names");
      }
    });
    return items.map(function (item) { return item.trim(); });
  }

  function checkSeverity(severity, ruleName) {
    if (SEVERITIES.indexOf(severity) < 0) {
      throw new TypeError('Rule "' + ruleName + '": severity must be one of ' + SEVERITIES.join(", "));
    }
    return severity;
  }

  function buildRule(name, options) {
    if (typeof name !== "string" || !name.trim()) throw new TypeError("buildRule needs a name");
    name = name.trim();
    if (!options || typeof options.check !== "function") {
      throw new TypeError('Rule "' + name + '" needs a check function');
    }
    var on = list(options.on, "on", name);
    on.forEach(function (event) {
      if (event.charAt(0) === "$" && ON_EVENTS.indexOf(event) < 0) {
        throw new TypeError('Rule "' + name + '": unknown event "' + event + '" (use ' + ON_EVENTS.join(", ") + ')');
      }
    });
    var before = list(options.before, "before", name);
    before.forEach(function (stepName) {
      if (stepName.charAt(0) === "$") {
        throw new TypeError('Rule "' + name + '": before takes step names, not events ("' + stepName + '")');
      }
    });
    var after = parseAfter(options.after, name);
    if (!on.length && !before.length && !after) {
      throw new TypeError('Rule "' + name + '" needs on, before or after to say when it runs');
    }
    return Object.freeze({
      kind: "rule",
      name: name,
      description: typeof options.description === "string" ? options.description : "",
      on: Object.freeze(on),
      before: Object.freeze(before),
      after: after,
      severity: checkSeverity(options.severity || "major", name),
      triggers: Object.freeze(extractRuleTriggers(options.check)),
      nextTargets: Object.freeze(extractRuleNextTargets(options.check)),
      stepReferences: Object.freeze(extractRuleStepReferences(options.check)),
      check: options.check
    });
  }

  function parseImport(item, bookName) {
    var name, version;
    if (typeof item === "string") {
      var trimmed = item.trim();
      if (!trimmed) throw new TypeError('Rulebook "' + bookName + '": import name cannot be empty');
      var at = trimmed.indexOf("@");
      if (at >= 0) {
        name = trimmed.slice(0, at).trim();
        var rawVer = trimmed.slice(at + 1).trim();
        if (!/^[1-9][0-9]*$/.test(rawVer)) {
          throw new TypeError('Rulebook "' + bookName + '": import "' + trimmed + '" must pin a positive integer version');
        }
        version = Number(rawVer);
      } else {
        name = trimmed;
      }
    } else if (item && typeof item === "object") {
      if (typeof item.name !== "string" || !item.name.trim()) {
        throw new TypeError('Rulebook "' + bookName + '": import needs a name');
      }
      name = item.name.trim();
      if (item.version !== undefined && item.version !== null) {
        if (typeof item.version !== "number" || !Number.isInteger(item.version) || item.version < 1) {
          throw new TypeError('Rulebook "' + bookName + '": import "' + name + '" version must be a positive integer');
        }
        version = item.version;
      }
    } else {
      throw new TypeError('Rulebook "' + bookName + '": imports must be strings or { name, version } objects');
    }
    if (!name) throw new TypeError('Rulebook "' + bookName + '": import name cannot be empty');
    if (name === bookName) throw new TypeError('Rulebook "' + bookName + '" cannot import itself');
    var ref = version !== undefined ? { name: name, version: version } : { name: name };
    return Object.freeze(ref);
  }

  function parseImports(raw, bookName) {
    if (raw === undefined || raw === null) return [];
    if (!Array.isArray(raw)) throw new TypeError('Rulebook "' + bookName + '": imports must be an array');
    if (raw.length > 16) throw new TypeError('Rulebook "' + bookName + '" can import at most 16 rulebooks');
    var seen = {};
    var out = [];
    raw.forEach(function (item) {
      var ref = parseImport(item, bookName);
      if (seen[ref.name]) {
        throw new TypeError('Rulebook "' + bookName + '" imports "' + ref.name + '" more than once');
      }
      seen[ref.name] = true;
      out.push(ref);
    });
    return out;
  }

  function rulebook(name, rules, options) {
    if (typeof name !== "string" || !name.trim()) throw new TypeError("rulebook needs a name");
    name = name.trim();
    if (!Array.isArray(rules)) {
      throw new TypeError('Rulebook "' + name + '" needs a list of rules');
    }
    var imports = parseImports(options && options.imports, name);
    var maxDuration = "";
    var maxDurationMs = 0;
    if (options && options.maxDuration !== undefined && options.maxDuration !== null && options.maxDuration !== "") {
      var md = parseDuration(options.maxDuration, 'Rulebook "' + name + '": maxDuration');
      maxDuration = md.wait;
      maxDurationMs = md.waitMs;
    }
    var stepsScope = parseStepsScope(options && options.steps, name);
    if (rules.length === 0 && imports.length === 0 && !maxDuration && !stepsScope) {
      throw new TypeError('Rulebook "' + name + '" needs at least one rule, import, maxDuration, or steps scope');
    }
    var seen = {};
    rules.forEach(function (rule) {
      if (!rule || rule.kind !== "rule") throw new TypeError('Rulebook "' + name + '": every rule must come from buildRule');
      if (seen[rule.name]) throw new TypeError('Rulebook "' + name + '" has two rules named "' + rule.name + '"');
      seen[rule.name] = true;
    });
    var book = { name: name, rules: Object.freeze(rules.slice()), imports: Object.freeze(imports) };
    if (maxDuration) {
      book.maxDuration = maxDuration;
      book.maxDurationMs = maxDurationMs;
    }
    if (stepsScope) {
      book.steps = stepsScope;
    }
    Object.defineProperty(book, MARK, { value: true });
    return Object.freeze(book);
  }

  var sdk = Object.freeze({ rulebook: rulebook, buildRule: buildRule, threadify: threadify });

  function requireModule(id) {
    if (id === "@threadify/rules") return sdk;
    throw new Error('Rulebooks can only import "@threadify/rules" (tried "' + id + '")');
  }

  function deepFreeze(value) {
    if (value && typeof value === "object" && !Object.isFrozen(value)) {
      Object.freeze(value);
      Object.keys(value).forEach(function (key) { deepFreeze(value[key]); });
    }
    return value;
  }

  function threadView(data) {
    var steps = (data.steps || []).map(deepFreeze);
    var denials = (data.denials || []).map(deepFreeze);
    var omittedSteps = deepFreeze(data.omittedSteps || {});
    var nextSteps = (data.nextSteps || []).map(deepFreeze);
    var refs = deepFreeze(data.refs || {});
    var rawParentId = refs["linkedThread:parent"];
    var parentId = typeof rawParentId === "string" && rawParentId.trim() ? rawParentId.trim() : null;
    var parentLoaded = false;
    var parentValue = null;
    var childrenCache = {};

    function latest(name) {
      for (var i = steps.length - 1; i >= 0; i--) if (steps[i].name === name) return steps[i];
      return null;
    }
    function loadParent() {
      if (parentLoaded) return parentValue;
      parentLoaded = true;
      if (typeof globalThis.__threadifyParent !== "function") return null;
      var raw = globalThis.__threadifyParent(data.id || "", stringify(refs));
      if (!raw || raw === "null") return null;
      var parsed = parse(raw);
      parentValue = parsed ? threadView(parsed) : null;
      return parentValue;
    }
    function loadChildren(rulebook) {
      var filter = "";
      if (rulebook !== undefined && rulebook !== null) {
        if (typeof rulebook !== "string") {
          throw new TypeError("thread.children(rulebook) expects a rulebook name string");
        }
        filter = rulebook.trim();
      }
      if (Object.prototype.hasOwnProperty.call(childrenCache, filter)) {
        return childrenCache[filter];
      }
      if (typeof globalThis.__threadifyChildren !== "function") {
        childrenCache[filter] = Object.freeze([]);
        return childrenCache[filter];
      }
      var raw = globalThis.__threadifyChildren(data.id || "", stringify(refs), filter);
      var list = raw ? parse(raw) : [];
      var views = Object.freeze((Array.isArray(list) ? list : []).map(threadView));
      childrenCache[filter] = views;
      return views;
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
      denials: Object.freeze(denials),
      omittedSteps: omittedSteps,
      nextSteps: Object.freeze(nextSteps),
      step: latest,
      stepsNamed: function (name) { return steps.filter(function (s) { return s.name === name; }); },
      stepsMatching: function (pattern) {
        if (typeof pattern !== "string" || !pattern) return [];
        return steps.filter(function (s) { return matchGlob(pattern, s.name); });
      },
      denialCount: function (pattern) {
        var total = 0;
        var hasPattern = pattern !== undefined && pattern !== null && pattern !== "";
        if (hasPattern && typeof pattern !== "string") {
          throw new TypeError("thread.denialCount(stepPattern) expects a string");
        }
        for (var i = 0; i < denials.length; i++) {
          var d = denials[i];
          if (!hasPattern || matchGlob(pattern, d.step || "")) {
            total += typeof d.count === "number" && d.count > 0 ? d.count : 1;
          }
        }
        return total;
      },
      has: function (name) { return latest(name) !== null; },
      succeeded: function (name) { var s = latest(name); return s !== null && s.status === "success"; },
      parent: loadParent,
      children: loadChildren,
      child: function (rulebook) {
        var list = loadChildren(rulebook);
        return list.length ? list[list.length - 1] : null;
      }
    });
  }

  function message(value) {
    return typeof value === "string" ? value : stringify(value);
  }

  var moduleRecord = { exports: {} };
  var current = null;

  function loadedRulebook() {
    var book = moduleRecord.exports;
    if (book && !book[MARK] && book["default"]) book = book["default"];
    if (!book || !book[MARK]) {
      throw new Error("A rulebook file must export a rulebook(...) as its default export");
    }
    return book;
  }

  function matches(rule, trigger) {
    if (trigger.kind === "step") {
      // A step whose name starts with "$" can't be targeted: `on` reads that as an event.
      if (trigger.step.charAt(0) === "$") return false;
      for (var i = 0; i < rule.on.length; i++) {
        var pat = rule.on[i];
        if (pat.charAt(0) !== "$" && matchGlob(pat, trigger.step)) return true;
      }
      return false;
    }
    if (trigger.kind === "before") return matchAnyPattern(rule.before, trigger.step);
    if (trigger.kind === "thread_start") {
      return rule.on.indexOf("$thread.started") >= 0;
    }
    if (trigger.kind === "thread_end") {
      return rule.on.indexOf("$thread.*") >= 0 ||
        (trigger.status !== "" && rule.on.indexOf("$thread." + trigger.status) >= 0);
    }
    if (trigger.kind === "job") {
      return rule.on.indexOf("$job.*") >= 0 ||
        (trigger.jobStatus !== "" && rule.on.indexOf("$job." + trigger.jobStatus) >= 0);
    }
    if (trigger.kind === "after") {
      if (!rule.after) return false;
      if (trigger.ruleName && rule.name !== trigger.ruleName) return false;
      return true;
    }
    return false;
  }

  function describe() {
    var book = loadedRulebook();
    var out = {
      name: book.name,
      imports: book.imports,
      rules: book.rules.map(function (rule) {
        var r = {
          name: rule.name,
          description: rule.description,
          on: rule.on,
          before: rule.before,
          severity: rule.severity
        };
        if (rule.after) r.after = rule.after;
        if (rule.triggers && rule.triggers.length) r.triggers = rule.triggers;
        if (rule.nextTargets && rule.nextTargets.length) r.nextTargets = rule.nextTargets;
        if (rule.stepReferences && rule.stepReferences.length) r.stepReferences = rule.stepReferences;
        try { r.checkSource = String(rule.check || ""); } catch (_) { r.checkSource = ""; }
        return r;
      })
    };
    if (book.maxDuration) {
      out.maxDuration = book.maxDuration;
      out.maxDurationMs = book.maxDurationMs;
    }
    if (book.steps) {
      out.steps = book.steps;
    }
    return stringify(out);
  }

  function profilesView(snapshot) {
    var raw = snapshot && typeof snapshot === "object" ? snapshot : {};
    var out = {};
    Object.keys(raw).forEach(function (slug) {
      var metricsRaw = raw[slug];
      if (!metricsRaw || typeof metricsRaw !== "object") return;
      var metricsOut = {};
      Object.keys(metricsRaw).forEach(function (metricKey) {
        var windowsRaw = metricsRaw[metricKey];
        if (!windowsRaw || typeof windowsRaw !== "object") return;
        var windowsCopy = {};
        Object.keys(windowsRaw).forEach(function (k) { windowsCopy[k] = windowsRaw[k]; });
        metricsOut[metricKey] = Object.freeze({
          within: function (win) {
            var key = typeof win === "string" ? win.trim() : "";
            if (!key || !Object.prototype.hasOwnProperty.call(windowsCopy, key)) {
              throw new Error('Profile metric "' + slug + "." + metricKey + '.within(' + stringify(win) + ')" was not resolved in this decision snapshot');
            }
            return windowsCopy[key];
          },
          allTime: function () {
            if (!Object.prototype.hasOwnProperty.call(windowsCopy, "allTime")) {
              throw new Error('Profile metric "' + slug + "." + metricKey + '.allTime()" was not resolved in this decision snapshot');
            }
            return windowsCopy["allTime"];
          }
        });
      });
      var frozenMetrics = Object.freeze(metricsOut);
      if (typeof Proxy === "function") {
        out[slug] = new Proxy(frozenMetrics, {
          get: function (target, prop) {
            if (typeof prop === "symbol" || Object.prototype.hasOwnProperty.call(target, prop)) {
              return target[prop];
            }
            throw new Error('Profile metric "' + slug + "." + String(prop) + '" was not declared or resolved in this decision snapshot');
          }
        });
      } else {
        out[slug] = frozenMetrics;
      }
    });
    var frozenProfiles = Object.freeze(out);
    if (typeof Proxy === "function") {
      return new Proxy(frozenProfiles, {
        get: function (target, prop) {
          if (typeof prop === "symbol" || Object.prototype.hasOwnProperty.call(target, prop)) {
            return target[prop];
          }
          throw new Error('Profile "' + String(prop) + '" was not declared or resolved in this decision snapshot');
        }
      });
    }
    return frozenProfiles;
  }

  function prepare(json) {
    var input = parse(json);
    var book = loadedRulebook();
    var trigger = {
      kind: input.trigger,
      step: input.step ? input.step.name : "",
      status: input.thread && input.thread.status ? String(input.thread.status) : "",
      jobStatus: input.job && input.job.status ? String(input.job.status) : "",
      ruleName: input.ruleName || ""
    };
    current = {
      book: book,
      kind: input.trigger,
      step: input.step ? deepFreeze(input.step) : null,
      deadlineAt: input.deadlineAt || null,
      job: input.job ? deepFreeze(input.job) : null,
      thread: threadView(input.thread || {}),
      profiles: profilesView(input.profiles)
    };
    var indexes = [];
    book.rules.forEach(function (rule, i) { if (matches(rule, trigger)) indexes.push(i); });
    return stringify(indexes);
  }

  function runRule(index) {
    var rule = current.book.rules[index];
    var isBefore = current.kind === "before";
    var verdict = { rule: rule.name, outcome: "passed", severity: rule.severity };
    var verdictTriggers = [];
    var ctx = Object.freeze({
      thread: current.thread,
      step: current.step,
      trigger: current.kind,
      deadlineAt: current.deadlineAt,
      job: current.job,
      profiles: current.profiles,
      violate: function (text, options) {
        if (verdict.outcome !== "passed") return;
        verdict.outcome = "violated";
        verdict.message = message(text);
        if (options && options.severity) verdict.severity = checkSeverity(options.severity, rule.name);
        if (options && options.evidence !== undefined) verdict.evidence = parse(stringify(options.evidence));
      },
      deny: function (text) {
        if (!isBefore) throw new Error("deny() only works in a before rule. Use violate() instead.");
        verdict.outcome = "denied";
        verdict.message = message(text);
      },
      next: function (stepsArg, options) {
        if (current.kind === "thread_end") {
          throw new Error("next() cannot be called in a terminal thread-end rule.");
        }
        var rawSteps = Array.isArray(stepsArg) ? stepsArg.slice() : [stepsArg];
        if (rawSteps.length === 0) {
          throw new TypeError("next(steps, options?) requires at least one step name or glob pattern");
        }
        var seenNext = {};
        var cleanSteps = [];
        rawSteps.forEach(function (item) {
          if (typeof item !== "string" || !item.trim()) {
            throw new TypeError("next(steps, options?) entries must be non-empty strings");
          }
          var trimmed = item.trim();
          if (trimmed.charAt(0) === "$") {
            throw new TypeError('next(steps, options?) cannot contain event or internal names ("' + trimmed + '")');
          }
          if (!seenNext[trimmed]) {
            seenNext[trimmed] = true;
            cleanSteps.push(trimmed);
          }
        });
        var mode = NEXT_STEP_GUIDED;
        var reason = "";
        if (options !== undefined && options !== null) {
          if (!isPlainObject(options)) {
            throw new TypeError("next() options must be a plain object ({ reason?, mode? })");
          }
          if (options.mode !== undefined && options.mode !== null) {
            if (options.mode !== NEXT_STEP_GUIDED && options.mode !== NEXT_STEP_STRICT) {
              throw new TypeError("next() options.mode must be threadify.GUIDED or threadify.STRICT");
            }
            mode = options.mode;
          }
          if (options.reason !== undefined && options.reason !== null) {
            reason = message(options.reason);
          }
        }
        var exp = { steps: cleanSteps, mode: mode };
        if (reason) exp.reason = reason;
        verdict.nextStep = exp;
      },
      closeThread: function (reason, options) {
        if (current.kind !== "step" && current.kind !== "after") {
          throw new Error("closeThread() only works in on (step) or after rules.");
        }
        if (verdict.closeThread) return;
        var closeStatus = "closed";
        if (options !== undefined && options !== null) {
          if (typeof options !== "object" || Array.isArray(options)) {
            throw new TypeError("closeThread() options must be an object");
          }
          if (options.status !== undefined && options.status !== null && options.status !== "") {
            if (typeof options.status !== "string" || CLOSE_STATUSES.indexOf(options.status) < 0) {
              throw new TypeError("closeThread() status must be one of " + CLOSE_STATUSES.join(", "));
            }
            closeStatus = options.status;
          }
        }
        var reasonText = reason === undefined || reason === null ? "" : message(reason);
        verdict.closeThread = { status: closeStatus, reason: reasonText };
      },
      triggerStep: function (stepName, input) {
        if (isBefore) {
          throw new Error("triggerStep() cannot be called in a before rule.");
        }
        if (typeof stepName !== "string" || !stepName.trim()) {
          throw new TypeError("triggerStep(name, input?) requires a non-empty step name");
        }
        if (verdictTriggers.length >= MAX_TRIGGERS_PER_RULE) {
          throw new Error('Rule "' + rule.name + '" exceeded maximum of ' + MAX_TRIGGERS_PER_RULE + ' triggerStep() calls');
        }
        var clonedInput = {};
        if (input !== undefined && input !== null) {
          if (!isPlainObject(input)) {
            throw new TypeError("triggerStep(name, input?) input must be a plain JSON object");
          }
          clonedInput = parse(stringify(input));
        }
        verdictTriggers.push({ job: stepName.trim(), input: clonedInput });
      }
    });
    try {
      var returned = rule.check(ctx);
      if (returned && typeof returned.then === "function") {
        throw new Error("Checks must be synchronous: they can't await anything.");
      }
      if (verdictTriggers.length > 0) {
        verdict.triggers = verdictTriggers;
      }
    } catch (err) {
      verdict = {
        rule: rule.name,
        outcome: "error",
        severity: rule.severity,
        message: String(err && err.message ? err.message : err)
      };
    }
    return stringify(verdict);
  }

  function fixed(name, value) {
    Object.defineProperty(globalThis, name, { value: value, writable: false, configurable: false, enumerable: false });
  }
  fixed("__threadifyModule", moduleRecord);
  fixed("__threadifyRequire", requireModule);
  fixed("__threadifyDescribe", describe);
  fixed("__threadifyPrepare", prepare);
  fixed("__threadifyRunRule", runRule);
})();
