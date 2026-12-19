// Threadify Entity Profiles SDK and compiler.
//
// This file runs inside the engine's QuickJS sandbox before a profile's code.
// It locks down anything non-deterministic or outside the sandbox, provides the
// `@threadify/profiles` module that `.profile.ts` files import, and exposes
// `__threadifyDescribeProfile()` which validates and serializes the profile
// manifest + Query ASTs to JSON.
// profiles.d.ts describes the same API for editors; keep them in step.
(function () {
  "use strict";

  // Nothing outside the profile definition: drop shared memory and GC-dependent objects.
  ["Atomics", "SharedArrayBuffer", "WeakRef", "FinalizationRegistry"].forEach(function (name) {
    delete globalThis[name];
  });

  // No clock or randomness: profile definitions must compile deterministically.
  var RealDate = Date;
  function noClock() {
    throw new Error("The clock isn't available in profiles: profile definitions must be deterministic.");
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
    throw new Error("Math.random isn't available in profiles: profile definitions must be deterministic.");
  };
  Object.freeze(Math);

  var stringify = JSON.stringify;

  var EXPR_MARK = typeof Symbol === "function" ? Symbol("threadify.expr") : "__threadifyExpr";
  var PRED_MARK = typeof Symbol === "function" ? Symbol("threadify.pred") : "__threadifyPred";
  var QUERY_MARK = typeof Symbol === "function" ? Symbol("threadify.query") : "__threadifyQuery";
  var VIEW_MARK = typeof Symbol === "function" ? Symbol("threadify.view") : "__threadifyView";
  var SECTION_MARK = typeof Symbol === "function" ? Symbol("threadify.section") : "__threadifySection";
  var PROFILE_MARK = typeof Symbol === "function" ? Symbol("threadify.profile") : "__threadifyProfile";

  var SLUG_RE = /^[a-z0-9](?:[a-z0-9_-]{0,98}[a-z0-9])?$/;
  var SECTION_KEY_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/;
  var METRIC_KEY_RE = /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/;
  var IDENT_RE = /^[a-zA-Z_][a-zA-Z0-9_]{0,62}$/;
  var BLOCK_ID_RE = /^[a-zA-Z0-9_-]{1,80}$/;

  var GRANULARITIES = Object.assign(Object.create(null), { hour: true, day: true, week: true, month: true });
  var RANGES = Object.assign(Object.create(null), { "7d": true, "30d": true, "90d": true });
  var DISPLAYS = Object.assign(Object.create(null), { card: true, table: true, line: true, bar: true, stat: true, gauge: true, donut: true, ranking: true });
  var DISPLAY_LIST = '"card", "stat", "gauge", "line", "bar", "donut", "ranking", or "table"';
  var ACCENTS = Object.assign(Object.create(null), { blue: true, green: true, red: true, yellow: true, purple: true, orange: true });
  var WIDTHS = Object.assign(Object.create(null), { wide: true, full: true });
  var BUILTIN_SOURCES = Object.assign(Object.create(null), {
    details: "Profile details"
  });

  function isPlainObject(v) {
    if (!v || typeof v !== "object" || Array.isArray(v)) return false;
    var proto = Object.getPrototypeOf(v);
    return proto === Object.prototype || proto === null;
  }

  function assertScalar(value, label) {
    if (typeof value === "string" || typeof value === "boolean") return value;
    if (typeof value === "number" && Number.isFinite(value)) return value;
    throw new TypeError(label + " must be a string, finite number, or boolean");
  }

  function assertNonEmptyString(value, label) {
    if (typeof value !== "string" || !value.trim()) {
      throw new TypeError(label + " must be a non-empty string");
    }
    return value.trim();
  }

  function parseJsonPath(path, label) {
    var parts;
    if (typeof path === "string") {
      if (!path.trim()) throw new TypeError(label + " path cannot be empty");
      parts = path.split(".");
    } else if (Array.isArray(path)) {
      parts = path.slice();
    } else {
      throw new TypeError(label + " path must be a string or an array of strings");
    }
    if (parts.length === 0 || parts.length > 6) {
      throw new TypeError(label + " path must have between 1 and 6 segments");
    }
    for (var i = 0; i < parts.length; i++) {
      if (typeof parts[i] !== "string" || !parts[i].trim()) {
        throw new TypeError(label + " path segments must be non-empty strings");
      }
      parts[i] = parts[i].trim();
    }
    return Object.freeze(parts);
  }

  function makePred(ast) {
    var obj = {};
    Object.defineProperty(obj, PRED_MARK, { value: ast });
    return Object.freeze(obj);
  }

  function unwrapPred(p, label) {
    if (!p || typeof p !== "object" || !p[PRED_MARK]) {
      throw new TypeError(label + " must be a predicate");
    }
    return p[PRED_MARK];
  }

  function makeExpr(ast) {
    var obj = {
      eq: function (value) {
        return makePred(Object.freeze({ op: "eq", expr: ast, value: assertScalar(value, "eq value") }));
      },
      neq: function (value) {
        return makePred(Object.freeze({ op: "neq", expr: ast, value: assertScalar(value, "neq value") }));
      },
      in: function (values) {
        if (!Array.isArray(values) || values.length === 0) {
          throw new TypeError("in(...) requires a non-empty array of scalar values");
        }
        var out = values.map(function (v) { return assertScalar(v, "in value"); });
        return makePred(Object.freeze({ op: "in", expr: ast, value: Object.freeze(out) }));
      },
      gt: function (value) {
        return makePred(Object.freeze({ op: "gt", expr: ast, value: assertScalar(value, "gt value") }));
      },
      gte: function (value) {
        return makePred(Object.freeze({ op: "gte", expr: ast, value: assertScalar(value, "gte value") }));
      },
      lt: function (value) {
        return makePred(Object.freeze({ op: "lt", expr: ast, value: assertScalar(value, "lt value") }));
      },
      lte: function (value) {
        return makePred(Object.freeze({ op: "lte", expr: ast, value: assertScalar(value, "lte value") }));
      },
      isNull: function () {
        return makePred(Object.freeze({ op: "isNull", expr: ast }));
      },
      isNotNull: function () {
        return makePred(Object.freeze({ op: "isNotNull", expr: ast }));
      },
      contains: function (substr) {
        if (typeof substr !== "string" || substr.length === 0) {
          throw new TypeError("contains(...) requires a non-empty string");
        }
        return makePred(Object.freeze({ op: "contains", expr: ast, value: substr }));
      },
      bucket: function (granularity) {
        if (typeof granularity !== "string" || !GRANULARITIES[granularity]) {
          throw new TypeError('bucket granularity must be one of "hour", "day", "week", "month"');
        }
        return makeExpr(Object.freeze({ kind: "bucket", granularity: granularity, arg: ast }));
      }
    };
    Object.defineProperty(obj, EXPR_MARK, { value: ast });
    return Object.freeze(obj);
  }

  function unwrapExpr(e, label) {
    if (!e || typeof e !== "object" || !e[EXPR_MARK]) {
      throw new TypeError(label + " must be an expression");
    }
    return e[EXPR_MARK];
  }

  function toNumericExpr(v, label) {
    if (typeof v === "number") {
      if (!Number.isFinite(v)) throw new TypeError(label + " must be a finite number");
      return Object.freeze({ kind: "lit", value: v });
    }
    return unwrapExpr(v, label);
  }

  function colExpr(name) {
    return makeExpr(Object.freeze({ kind: "col", name: name }));
  }

  // Column helpers
  var threadCols = Object.freeze({
    id: colExpr("thread.id"),
    rulebook: colExpr("thread.rulebook"),
    rulebookVersion: colExpr("thread.rulebookVersion"),
    status: colExpr("thread.status"),
    owner: colExpr("thread.owner"),
    createdAt: colExpr("thread.createdAt"),
    completedAt: colExpr("thread.completedAt"),
    durationMs: colExpr("thread.durationMs")
  });

  var stepCols = Object.freeze({
    id: colExpr("step.id"),
    threadId: colExpr("step.threadId"),
    stepName: colExpr("step.stepName"),
    status: colExpr("step.status"),
    retries: colExpr("step.retries"),
    actor: colExpr("step.actor"),
    service: colExpr("step.service"),
    startedAt: colExpr("step.startedAt"),
    finishedAt: colExpr("step.finishedAt"),
    durationMs: colExpr("step.durationMs"),
    firstSeenAt: colExpr("step.firstSeenAt"),
    lastUpdatedAt: colExpr("step.lastUpdatedAt")
  });

  var col = Object.freeze({
    id: colExpr("id"),
    rulebook: colExpr("rulebook"),
    rulebookVersion: colExpr("rulebookVersion"),
    status: colExpr("status"),
    owner: colExpr("owner"),
    createdAt: colExpr("createdAt"),
    completedAt: colExpr("completedAt"),
    durationMs: colExpr("durationMs"),
    threadId: colExpr("threadId"),
    stepId: colExpr("stepId"),
    stepName: colExpr("stepName"),
    retries: colExpr("retries"),
    actor: colExpr("actor"),
    service: colExpr("service"),
    startedAt: colExpr("startedAt"),
    finishedAt: colExpr("finishedAt"),
    firstSeenAt: colExpr("firstSeenAt"),
    lastUpdatedAt: colExpr("lastUpdatedAt"),
    severity: colExpr("severity"),
    violationType: colExpr("violationType"),
    rule: colExpr("rule"),
    rulebook: colExpr("rulebook"),
    timestamp: colExpr("timestamp"),
    name: colExpr("name"),
    recordedAt: colExpr("recordedAt"),
    thread: threadCols,
    step: stepCols,
    context: function (path) {
      return makeExpr(Object.freeze({ kind: "context", path: parseJsonPath(path, "col.context"), cast: "text" }));
    },
    contextNumber: function (path) {
      return makeExpr(Object.freeze({ kind: "context", path: parseJsonPath(path, "col.contextNumber"), cast: "number" }));
    },
    contextBool: function (path) {
      return makeExpr(Object.freeze({ kind: "context", path: parseJsonPath(path, "col.contextBool"), cast: "bool" }));
    },
    payload: function (path) {
      return makeExpr(Object.freeze({ kind: "payload", path: parseJsonPath(path, "col.payload"), cast: "text" }));
    },
    payloadNumber: function (path) {
      return makeExpr(Object.freeze({ kind: "payload", path: parseJsonPath(path, "col.payloadNumber"), cast: "number" }));
    },
    payloadBool: function (path) {
      return makeExpr(Object.freeze({ kind: "payload", path: parseJsonPath(path, "col.payloadBool"), cast: "bool" }));
    },
    field: function (name) {
      var trimmed = assertNonEmptyString(name, "col.field name");
      return colExpr(trimmed);
    }
  });

  // Predicate helpers
  function and() {
    if (arguments.length === 0) throw new TypeError("and(...) requires at least one predicate");
    var children = [];
    for (var i = 0; i < arguments.length; i++) {
      children.push(unwrapPred(arguments[i], "and argument"));
    }
    return makePred(Object.freeze({ op: "and", children: Object.freeze(children) }));
  }

  function or() {
    if (arguments.length === 0) throw new TypeError("or(...) requires at least one predicate");
    var children = [];
    for (var i = 0; i < arguments.length; i++) {
      children.push(unwrapPred(arguments[i], "or argument"));
    }
    return makePred(Object.freeze({ op: "or", children: Object.freeze(children) }));
  }

  function not(predicate) {
    return makePred(Object.freeze({ op: "not", children: Object.freeze([unwrapPred(predicate, "not argument")]) }));
  }

  function hasTag(tag) {
    return makePred(Object.freeze({ op: "hasTag", tag: assertNonEmptyString(tag, "hasTag") }));
  }

  function hasStep(step, status) {
    var node = { op: "hasStep", step: assertNonEmptyString(step, "hasStep step") };
    if (status !== undefined && status !== null) {
      node.status = assertNonEmptyString(status, "hasStep status");
    }
    return makePred(Object.freeze(node));
  }

  function hasViolation(severity) {
    var node = { op: "hasViolation" };
    if (severity !== undefined && severity !== null) {
      node.severity = assertNonEmptyString(severity, "hasViolation severity");
    }
    return makePred(Object.freeze(node));
  }

  // Aggregation helpers
  var agg = Object.freeze({
    count: function (arg) {
      var node = { kind: "agg", fn: "count" };
      if (arg !== undefined && arg !== null) {
        node.arg = unwrapExpr(arg, "agg.count argument");
      }
      return makeExpr(Object.freeze(node));
    },
    countDistinct: function (arg) {
      return makeExpr(Object.freeze({ kind: "agg", fn: "countDistinct", arg: unwrapExpr(arg, "agg.countDistinct argument") }));
    },
    sum: function (arg) {
      return makeExpr(Object.freeze({ kind: "agg", fn: "sum", arg: unwrapExpr(arg, "agg.sum argument") }));
    },
    avg: function (arg) {
      return makeExpr(Object.freeze({ kind: "agg", fn: "avg", arg: unwrapExpr(arg, "agg.avg argument") }));
    },
    min: function (arg) {
      return makeExpr(Object.freeze({ kind: "agg", fn: "min", arg: unwrapExpr(arg, "agg.min argument") }));
    },
    max: function (arg) {
      return makeExpr(Object.freeze({ kind: "agg", fn: "max", arg: unwrapExpr(arg, "agg.max argument") }));
    },
    rate: function (predicate) {
      return makeExpr(Object.freeze({ kind: "agg", fn: "rate", predicate: unwrapPred(predicate, "agg.rate predicate") }));
    },
    percentile: function (p, arg) {
      if (typeof p !== "number" || !Number.isFinite(p) || p <= 0 || p >= 1) {
        throw new TypeError("agg.percentile p must be a number strictly between 0 and 1");
      }
      return makeExpr(Object.freeze({
        kind: "agg",
        fn: "percentile",
        percentile: p,
        arg: unwrapExpr(arg, "agg.percentile argument")
      }));
    }
  });

  // Arithmetic / literal helpers
  var expr = Object.freeze({
    lit: function (value) {
      return makeExpr(Object.freeze({ kind: "lit", value: assertScalar(value, "expr.lit value") }));
    },
    add: function (a, b) {
      return makeExpr(Object.freeze({ kind: "arith", op: "add", left: toNumericExpr(a, "expr.add left"), right: toNumericExpr(b, "expr.add right") }));
    },
    sub: function (a, b) {
      return makeExpr(Object.freeze({ kind: "arith", op: "sub", left: toNumericExpr(a, "expr.sub left"), right: toNumericExpr(b, "expr.sub right") }));
    },
    mul: function (a, b) {
      return makeExpr(Object.freeze({ kind: "arith", op: "mul", left: toNumericExpr(a, "expr.mul left"), right: toNumericExpr(b, "expr.mul right") }));
    },
    div: function (a, b) {
      return makeExpr(Object.freeze({ kind: "arith", op: "div", left: toNumericExpr(a, "expr.div left"), right: toNumericExpr(b, "expr.div right") }));
    },
    round: function (a, precision) {
      var node = { kind: "arith", op: "round", left: toNumericExpr(a, "expr.round argument") };
      if (precision !== undefined && precision !== null) {
        if (typeof precision !== "number" || !Number.isInteger(precision) || precision < 0 || precision > 10) {
          throw new TypeError("expr.round precision must be an integer between 0 and 10");
        }
        node.precision = precision;
      }
      return makeExpr(Object.freeze(node));
    }
  });

  // Immutable Query Builder
  function makeQuery(state) {
    function clone(patch) {
      var next = {
        version: state.version,
        from: state.from,
        stepName: state.stepName,
        substepName: state.substepName,
        where: state.where,
        select: state.select,
        groupBy: state.groupBy,
        having: state.having,
        orderBy: state.orderBy,
        limit: state.limit
      };
      Object.keys(patch).forEach(function (k) { next[k] = patch[k]; });
      return makeQuery(next);
    }

    var builder = {
      where: function (predicate) {
        var pred = unwrapPred(predicate, "query.where predicate");
        var combined = state.where
          ? Object.freeze({ op: "and", children: Object.freeze([state.where, pred]) })
          : pred;
        return clone({ where: combined });
      },
      select: function (fields) {
        if (!isPlainObject(fields)) {
          throw new TypeError("query.select expects an object mapping aliases to expressions");
        }
        var keys = Object.keys(fields);
        if (keys.length === 0 || keys.length > 10) {
          throw new TypeError("query.select must specify between 1 and 10 fields");
        }
        var out = [];
        for (var i = 0; i < keys.length; i++) {
          var alias = keys[i];
          if (!IDENT_RE.test(alias)) {
            throw new TypeError('query.select alias "' + alias + '" must be a valid identifier');
          }
          out.push(Object.freeze({
            alias: alias,
            expr: unwrapExpr(fields[alias], 'query.select["' + alias + '"]')
          }));
        }
        return clone({ select: Object.freeze(out) });
      },
      groupBy: function () {
        if (arguments.length === 0) {
          throw new TypeError("query.groupBy requires at least one field");
        }
        var items = state.groupBy ? state.groupBy.slice() : [];
        for (var i = 0; i < arguments.length; i++) {
          items.push(assertNonEmptyString(arguments[i], "query.groupBy field"));
        }
        return clone({ groupBy: Object.freeze(items) });
      },
      having: function (predicate) {
        var pred = unwrapPred(predicate, "query.having predicate");
        var combined = state.having
          ? Object.freeze({ op: "and", children: Object.freeze([state.having, pred]) })
          : pred;
        return clone({ having: combined });
      },
      orderBy: function (field, dir) {
        var name = assertNonEmptyString(field, "query.orderBy field");
        var direction = dir === undefined || dir === null ? "asc" : dir;
        if (direction !== "asc" && direction !== "desc") {
          throw new TypeError('query.orderBy direction must be "asc" or "desc"');
        }
        var items = state.orderBy ? state.orderBy.slice() : [];
        items.push(Object.freeze({ field: name, dir: direction }));
        return clone({ orderBy: Object.freeze(items) });
      },
      limit: function (n) {
        if (typeof n !== "number" || !Number.isInteger(n) || n < 1 || n > 1000) {
          throw new TypeError("query.limit must be an integer between 1 and 1000");
        }
        return clone({ limit: n });
      }
    };

    Object.defineProperty(builder, QUERY_MARK, { value: state });
    return Object.freeze(builder);
  }

  function serializeQuery(builder, metricKey) {
    if (!builder || typeof builder !== "object" || !builder[QUERY_MARK]) {
      throw new TypeError('Metric "' + metricKey + '": query must be created with query.threads(), query.steps(), query.violations(), or query.substeps()');
    }
    var state = builder[QUERY_MARK];
    if (!state.select || state.select.length === 0) {
      throw new TypeError('Metric "' + metricKey + '": query must call .select(...) with at least one field');
    }
    var ast = { version: 1, from: state.from };
    if (state.stepName) ast.stepName = state.stepName;
    if (state.substepName) ast.substepName = state.substepName;
    if (state.where) ast.where = state.where;
    ast.select = state.select;
    if (state.groupBy && state.groupBy.length > 0) ast.groupBy = state.groupBy;
    if (state.having) ast.having = state.having;
    if (state.orderBy && state.orderBy.length > 0) ast.orderBy = state.orderBy;
    if (state.limit !== undefined) ast.limit = state.limit;
    return ast;
  }

  var query = Object.freeze({
    threads: function () {
      return makeQuery({ version: 1, from: "threads" });
    },
    steps: function (stepName) {
      var state = { version: 1, from: "steps" };
      if (stepName !== undefined && stepName !== null) {
        state.stepName = assertNonEmptyString(stepName, "query.steps stepName");
      }
      return makeQuery(state);
    },
    violations: function () {
      return makeQuery({ version: 1, from: "violations" });
    },
    substeps: function (substepName, stepName) {
      var state = { version: 1, from: "substeps" };
      if (substepName !== undefined && substepName !== null) {
        state.substepName = assertNonEmptyString(substepName, "query.substeps substepName");
      }
      if (stepName !== undefined && stepName !== null) {
        state.stepName = assertNonEmptyString(stepName, "query.substeps stepName");
      }
      return makeQuery(state);
    }
  });

  // Overview view builder
  function parseBlockPresentation(b, label) {
    var out = {};
    if (b.accent !== undefined && b.accent !== null) {
      if (typeof b.accent !== "string" || !ACCENTS[b.accent]) {
        throw new TypeError('view block "' + label + '": accent must be "blue", "green", "red", "yellow", "purple", or "orange"');
      }
      out.accent = b.accent;
    }
    if (b.width !== undefined && b.width !== null) {
      if (typeof b.width !== "string" || !WIDTHS[b.width]) {
        throw new TypeError('view block "' + label + '": width must be "wide" or "full"');
      }
      out.width = b.width;
    }
    if (b.goal !== undefined && b.goal !== null) {
      if (typeof b.goal !== "number" || !Number.isFinite(b.goal) || b.goal <= 0) {
        throw new TypeError('view block "' + label + '": goal must be a positive number');
      }
      out.goal = b.goal;
    }
    return out;
  }

  function presentationOf(b) {
    var out = {};
    if (b.accent !== undefined) out.accent = b.accent;
    if (b.width !== undefined) out.width = b.width;
    if (b.goal !== undefined) out.goal = b.goal;
    return out;
  }

  function view(options) {
    if (!isPlainObject(options)) {
      throw new TypeError("view(...) expects an options object");
    }
    var title = assertNonEmptyString(options.title, "view title");
    if (title.length > 100) {
      throw new TypeError("view title must contain 1-100 characters");
    }
    var description = "";
    if (options.description !== undefined && options.description !== null) {
      if (typeof options.description !== "string") {
        throw new TypeError("view description must be a string");
      }
      if (options.description.length > 500) {
        throw new TypeError("view description must contain at most 500 characters");
      }
      description = options.description;
    }
    if (typeof options.range !== "string" || !RANGES[options.range]) {
      throw new TypeError('view range must be "7d", "30d", or "90d"');
    }
    var columns = options.columns === undefined || options.columns === null ? 2 : options.columns;
    if (columns !== 1 && columns !== 2) {
      throw new TypeError("view columns must be 1 or 2");
    }
    if (!Array.isArray(options.blocks) || options.blocks.length < 1 || options.blocks.length > 100) {
      throw new TypeError("view must contain 1-100 blocks");
    }

    var parsedBlocks = [];
    for (var i = 0; i < options.blocks.length; i++) {
      var b = options.blocks[i];
      if (!isPlainObject(b)) {
        throw new TypeError("view block " + i + " must be an object");
      }
      var hasSource = b.source !== undefined && b.source !== null;
      var hasMetric = b.metric !== undefined && b.metric !== null;
      var hasField = b.field !== undefined && b.field !== null;
      if (hasMetric && hasField) {
        throw new TypeError("view block " + i + " cannot specify both metric and field");
      }
      var hasMetricRef = hasMetric || hasField;
      var metricRefVal = hasField ? b.field : b.metric;
      if (hasSource && hasMetricRef) {
        throw new TypeError("view block " + i + " cannot specify both source and metric/field");
      }
      if (!hasSource && !hasMetricRef) {
        throw new TypeError("view block " + i + " must specify either source, field, or metric");
      }

      var customId = undefined;
      if (b.id !== undefined && b.id !== null) {
        if (typeof b.id !== "string" || !BLOCK_ID_RE.test(b.id)) {
          throw new TypeError('view block id "' + String(b.id) + '" must contain 1-80 letters, numbers, dashes, or underscores');
        }
        customId = b.id;
      }

      var customTitle = undefined;
      if (b.title !== undefined && b.title !== null) {
        customTitle = assertNonEmptyString(b.title, "view block title");
        if (customTitle.length > 100) {
          throw new TypeError("view block title must contain 1-100 characters");
        }
      }
      var presentation = parseBlockPresentation(b, hasMetricRef ? String(metricRefVal) : String(b.source));

      if (hasSource) {
        if (typeof b.source !== "string" || !BUILTIN_SOURCES[b.source]) {
          throw new TypeError('unsupported Overview data source: "' + String(b.source) + '"');
        }
        if (b.display !== undefined && b.display !== null) {
          throw new TypeError('view block "' + b.source + '": display is only allowed on metric blocks');
        }
        if (presentation.goal !== undefined) {
          throw new TypeError('view block "' + b.source + '": goal is only allowed on gauge metric blocks');
        }
        parsedBlocks.push(Object.freeze(Object.assign({
          kind: "builtin",
          id: customId || b.source,
          source: b.source,
          title: customTitle || BUILTIN_SOURCES[b.source]
        }, presentation)));
      } else {
        var metricKey = assertNonEmptyString(metricRefVal, hasField ? "view block field" : "view block metric");
        if (typeof b.display !== "string" || !DISPLAYS[b.display]) {
          throw new TypeError('view metric block "' + metricKey + '": display must be ' + DISPLAY_LIST);
        }
        if (presentation.goal !== undefined && b.display !== "gauge") {
          throw new TypeError('view metric block "' + metricKey + '": goal is only allowed with display "gauge"');
        }
        var blockId = customId || ("metric_" + metricKey);
        if (!BLOCK_ID_RE.test(blockId)) {
          throw new TypeError('view block id "' + blockId + '" must contain 1-80 letters, numbers, dashes, or underscores');
        }
        parsedBlocks.push(Object.freeze(Object.assign({
          kind: "metric",
          id: blockId,
          metricKey: metricKey,
          display: b.display,
          title: customTitle
        }, presentation)));
      }
    }

    var rawView = Object.freeze({
      schemaVersion: 1,
      title: title,
      description: description,
      range: options.range,
      columns: columns,
      blocks: Object.freeze(parsedBlocks)
    });
    var viewObj = {
      title: title,
      description: description,
      range: options.range,
      columns: columns,
      blocks: options.blocks.slice()
    };
    Object.defineProperty(viewObj, VIEW_MARK, { value: rawView });
    return Object.freeze(viewObj);
  }

  function resolveOverview(rawView, metricsByKey, slug) {
    if (rawView === undefined || rawView === null) return undefined;
    if (!rawView || typeof rawView !== "object" || !rawView[VIEW_MARK]) {
      throw new TypeError('Profile "' + slug + '": overview must be created with view(...)');
    }
    var v = rawView[VIEW_MARK];
    var seenIds = Object.create(null);
    var seenBindings = Object.create(null);
    var blocks = [];

    for (var i = 0; i < v.blocks.length; i++) {
      var b = v.blocks[i];
      if (seenIds[b.id]) {
        throw new TypeError('Profile "' + slug + '": duplicate overview block id "' + b.id + '"');
      }
      seenIds[b.id] = true;

      if (b.kind === "builtin") {
        if (seenBindings[b.source]) {
          throw new TypeError('Profile "' + slug + '": overview data source "' + b.source + '" can only be used once');
        }
        seenBindings[b.source] = true;
        blocks.push(Object.assign({
          id: b.id,
          source: b.source,
          title: b.title
        }, presentationOf(b)));
      } else {
        var metric = metricsByKey[b.metricKey];
        if (!metric) {
          throw new TypeError('Profile "' + slug + '": overview references unknown metric "' + b.metricKey + '"');
        }
        var binding = "metric:" + b.metricKey;
        if (seenBindings[binding]) {
          throw new TypeError('Profile "' + slug + '": overview metric "' + b.metricKey + '" can only be used once');
        }
        seenBindings[binding] = true;
        var title = b.title || metric.label;
        if (!title || title.length > 100) {
          throw new TypeError('Profile "' + slug + '": overview block title for metric "' + b.metricKey + '" must contain 1-100 characters');
        }
        if (b.display === "gauge" && b.goal === undefined && metric.unit !== "%") {
          throw new TypeError('Profile "' + slug + '": gauge for metric "' + b.metricKey + '" needs a goal (or a "%" metric unit)');
        }
        blocks.push(Object.assign({
          id: b.id,
          source: "configuredMetric",
          metricKey: b.metricKey,
          title: title,
          display: b.display
        }, presentationOf(b)));
      }
    }

    return {
      schemaVersion: v.schemaVersion,
      title: v.title,
      description: v.description,
      range: v.range,
      columns: v.columns,
      blocks: blocks
    };
  }

  // Section builder
  function parseMetricField(slug, key, def, sectionKey) {
    if (!METRIC_KEY_RE.test(key)) {
      throw new TypeError('Profile "' + slug + '": metric key "' + key + '" must start with a letter or digit and contain only letters, digits, dashes, or underscores (max 64 chars)');
    }
    if (!isPlainObject(def)) {
      throw new TypeError('Profile "' + slug + '": metric "' + key + '" must be an object');
    }
    var label = assertNonEmptyString(def.label, 'Metric "' + key + '" label');
    if (label.length > 100) {
      throw new TypeError('Metric "' + key + '" label must contain 1-100 characters');
    }

    var metricDesc = undefined;
    if (def.description !== undefined && def.description !== null) {
      if (typeof def.description !== "string") {
        throw new TypeError('Metric "' + key + '" description must be a string');
      }
      if (def.description.length > 500) {
        throw new TypeError('Metric "' + key + '" description must contain at most 500 characters');
      }
      if (def.description.length > 0) metricDesc = def.description;
    }

    var unit = undefined;
    if (def.unit !== undefined && def.unit !== null) {
      if (typeof def.unit !== "string") {
        throw new TypeError('Metric "' + key + '" unit must be a string');
      }
      if (def.unit.trim().length > 32) {
        throw new TypeError('Metric "' + key + '" unit must contain at most 32 characters');
      }
      if (def.unit.trim().length > 0) unit = def.unit.trim();
    }

    Object.keys(def).forEach(function (field) {
      if (["label", "description", "unit", "query"].indexOf(field) < 0) {
        throw new TypeError('Metric "' + key + '" has unknown property "' + field + '"');
      }
    });
    if (def.query === undefined || def.query === null) {
      throw new TypeError('Metric "' + key + '" must define a query using query.steps/threads/violations/substeps(...)');
    }

    var spec = { key: key, label: label };
    if (sectionKey) spec.section = sectionKey;
    if (metricDesc !== undefined) spec.description = metricDesc;
    if (unit !== undefined) spec.unit = unit;
    spec.query = serializeQuery(def.query, key);
    return spec;
  }

  function section(options) {
    if (!isPlainObject(options)) {
      throw new TypeError("section(...) expects an options object");
    }
    var label = assertNonEmptyString(options.label, "section label");
    if (label.length > 100) {
      throw new TypeError("section label must contain 1-100 characters");
    }
    var description = undefined;
    if (options.description !== undefined && options.description !== null) {
      if (typeof options.description !== "string") {
        throw new TypeError("section description must be a string");
      }
      if (options.description.length > 500) {
        throw new TypeError("section description must contain at most 500 characters");
      }
      if (options.description.length > 0) description = options.description;
    }
    if (!isPlainObject(options.fields)) {
      throw new TypeError("section fields must be a plain object");
    }
    var fieldKeys = Object.keys(options.fields);
    if (fieldKeys.length < 1 || fieldKeys.length > 50) {
      throw new TypeError("section must declare between 1 and 50 fields");
    }
    Object.keys(options).forEach(function (prop) {
      if (["label", "description", "fields"].indexOf(prop) < 0) {
        throw new TypeError('section has unknown property "' + prop + '"');
      }
    });
    var raw = Object.freeze({
      label: label,
      description: description,
      fields: options.fields
    });
    var obj = { label: label, fields: options.fields };
    if (description !== undefined) obj.description = description;
    Object.defineProperty(obj, SECTION_MARK, { value: raw });
    return Object.freeze(obj);
  }

  // Profile builder
  function profile(slug, options) {
    if (typeof slug !== "string" || !SLUG_RE.test(slug)) {
      throw new TypeError('Profile slug "' + String(slug) + '" must be lowercase letters, numbers, dashes, or underscores (1-100 chars, starting and ending with a letter or digit)');
    }
    if (!isPlainObject(options)) {
      throw new TypeError('Profile "' + slug + '" requires an options object');
    }

    var name = assertNonEmptyString(options.name, 'Profile "' + slug + '" name');
    if (name.length > 255) {
      throw new TypeError('Profile "' + slug + '" name must contain 1-255 characters');
    }

    var description = "";
    if (options.description !== undefined && options.description !== null) {
      if (typeof options.description !== "string") {
        throw new TypeError('Profile "' + slug + '" description must be a string');
      }
      if (options.description.length > 500) {
        throw new TypeError('Profile "' + slug + '" description must contain at most 500 characters');
      }
      description = options.description;
    }

    if (!Array.isArray(options.refs) || options.refs.length < 1 || options.refs.length > 5) {
      throw new TypeError('Profile "' + slug + '" must declare between 1 and 5 refs');
    }
    var refs = [];
    var seenRefs = Object.create(null);
    for (var r = 0; r < options.refs.length; r++) {
      var refKey = assertNonEmptyString(options.refs[r], 'Profile "' + slug + '" ref[' + r + ']');
      if (refKey.length > 255) {
        throw new TypeError('Profile "' + slug + '" ref "' + refKey + '" must contain at most 255 characters');
      }
      if (seenRefs[refKey]) {
        throw new TypeError('Profile "' + slug + '" has duplicate ref "' + refKey + '"');
      }
      seenRefs[refKey] = true;
      refs.push(refKey);
    }

    var metrics = [];
    var metricsByKey = Object.create(null);
    var sections = [];

    if (options.sections !== undefined && options.sections !== null) {
      if (!isPlainObject(options.sections)) {
        throw new TypeError('Profile "' + slug + '": sections must be a plain object');
      }
      var sectionKeys = Object.keys(options.sections);
      if (sectionKeys.length > 25) {
        throw new TypeError('Profile "' + slug + '": at most 25 sections are allowed');
      }
      for (var s = 0; s < sectionKeys.length; s++) {
        var secKey = sectionKeys[s];
        if (!SECTION_KEY_RE.test(secKey)) {
          throw new TypeError('Profile "' + slug + '": section key "' + secKey + '" must be lowercase letters, numbers, dashes, or underscores (max 64 chars)');
        }
        var rawSec = options.sections[secKey];
        var secDef = rawSec && typeof rawSec === "object" && rawSec[SECTION_MARK]
          ? rawSec[SECTION_MARK]
          : section(rawSec)[SECTION_MARK];
        var secFields = [];
        var secFieldKeys = Object.keys(secDef.fields);
        for (var sf = 0; sf < secFieldKeys.length; sf++) {
          var fKey = secFieldKeys[sf];
          if (metricsByKey[fKey]) {
            throw new TypeError('Profile "' + slug + '": duplicate field key "' + fKey + '" across sections');
          }
          var fSpec = parseMetricField(slug, fKey, secDef.fields[fKey], secKey);
          secFields.push(fSpec);
          metrics.push(fSpec);
          metricsByKey[fKey] = fSpec;
        }
        var secEntry = { key: secKey, label: secDef.label, fields: secFields };
        if (secDef.description !== undefined) secEntry.description = secDef.description;
        sections.push(secEntry);
      }
    }

    if (options.metrics !== undefined && options.metrics !== null) {
      if (!isPlainObject(options.metrics)) {
        throw new TypeError('Profile "' + slug + '": metrics must be a plain object');
      }
      var metricKeys = Object.keys(options.metrics);
      for (var m = 0; m < metricKeys.length; m++) {
        var key = metricKeys[m];
        if (metricsByKey[key]) {
          throw new TypeError('Profile "' + slug + '": duplicate field key "' + key + '"');
        }
        var spec = parseMetricField(slug, key, options.metrics[key], "");
        metrics.push(spec);
        metricsByKey[key] = spec;
      }
    }

    if (metrics.length > 100) {
      throw new TypeError('Profile "' + slug + '": at most 100 total fields/metrics are allowed');
    }

    var overview = resolveOverview(options.overview, metricsByKey, slug);

    var manifest = {
      slug: slug,
      name: name,
      description: description,
      refs: refs,
      metrics: metrics
    };
    if (sections.length > 0) {
      manifest.sections = sections;
    }
    if (overview !== undefined) {
      manifest.overview = overview;
    }

    var defObj = { slug: slug, name: name };
    Object.defineProperty(defObj, PROFILE_MARK, { value: manifest });
    return Object.freeze(defObj);
  }

  var sdk = Object.freeze({
    profile: profile,
    section: section,
    query: query,
    col: col,
    agg: agg,
    expr: expr,
    and: and,
    or: or,
    not: not,
    hasTag: hasTag,
    hasStep: hasStep,
    hasViolation: hasViolation,
    view: view
  });

  function requireModule(id) {
    if (id === "@threadify/profiles") return sdk;
    throw new Error('Profiles can only import "@threadify/profiles" (tried "' + id + '")');
  }

  var moduleRecord = { exports: {} };

  function loadedProfile() {
    var def = moduleRecord.exports;
    if (def && !def[PROFILE_MARK] && def["default"]) def = def["default"];
    if (!def || !def[PROFILE_MARK]) {
      throw new Error("A profile file must export a profile(...) as its default export");
    }
    return def[PROFILE_MARK];
  }

  function describeProfile() {
    return stringify(loadedProfile());
  }

  function fixed(name, value) {
    Object.defineProperty(globalThis, name, {
      value: value,
      writable: false,
      configurable: false,
      enumerable: false
    });
  }

  fixed("__threadifyModule", moduleRecord);
  fixed("__threadifyRequire", requireModule);
  fixed("__threadifyDescribeProfile", describeProfile);
})();
