package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This uses the compiled Engine and the actual SDK packages, not mock RPC
// services. The standalone harness requires explicitly supplied disposable
// PostgreSQL and owns the Engine/Registry processes and their cleanup.
func TestStandaloneGRPCSDKs(t *testing.T) {
	runStandaloneWorkload(t, false, func(t *testing.T, base, key string, _ *pgxpool.Pool) {
		t.Run("direct", func(t *testing.T) { runGRPCSDKClients(t, base, key) })
		t.Run("proxy_prefix", func(t *testing.T) {
			target, err := url.Parse(base)
			if err != nil {
				t.Fatal(err)
			}
			proxy := httputil.NewSingleHostReverseProxy(target)
			rpcProxy := httputil.NewSingleHostReverseProxy(target)
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.Protocols = new(http.Protocols)
			transport.Protocols.SetUnencryptedHTTP2(true)
			rpcProxy.Transport = transport
			defer transport.CloseIdleConnections()
			upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/threadify.v1.ThreadifyService/") {
					rpcProxy.ServeHTTP(w, r)
					return
				}
				proxy.ServeHTTP(w, r)
			})
			server := httptest.NewUnstartedServer(http.StripPrefix("/proxy/threadify", upstream))
			server.Config.Protocols = new(http.Protocols)
			server.Config.Protocols.SetHTTP1(true)
			server.Config.Protocols.SetUnencryptedHTTP2(true)
			server.Start()
			defer server.Close()
			runGRPCSDKClients(t, server.URL+"/proxy/threadify", key)
		})
	})
}

func runGRPCSDKClients(t *testing.T, base, key string) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	threadKey := "grpc-smoke:" + uuid.NewString()
	env := append(os.Environ(),
		"THREADIFY_ENGINE_URL="+base, "THREADIFY_TEST_API_KEY="+key,
		"THREADIFY_TEST_THREAD_KEY="+threadKey, "THREADIFY_TEST_ROOT="+root,
		"PYTHONPATH="+filepath.Join(root, "threadify-sdk-python"))
	run := func(t *testing.T, program, dir, extension, source string) map[string]string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "grpc-client"+extension)
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		args := []string{path}
		if program == "go" {
			args = []string{"run", path}
		}
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir, cmd.Env = dir, env
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("SDK process: %v\n%s\n%s", err,
				strings.ReplaceAll(stdout.String(), key, "[redacted]"),
				strings.ReplaceAll(stderr.String(), key, "[redacted]"))
		}
		var result map[string]string
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("SDK result: %v: %s", err, strings.ReplaceAll(stdout.String(), key, "[redacted]"))
		}
		return result
	}
	created := run(t, "node", root, ".mjs", grpcNodeSmoke)
	if created["thread_id"] == "" || created["rulebook"] == "" {
		t.Fatalf("missing Node result: %v", created)
	}
	env = append(env, "THREADIFY_TEST_THREAD_ID="+created["thread_id"], "THREADIFY_TEST_RULEBOOK="+created["rulebook"])
	t.Run("go", func(t *testing.T) {
		result := run(t, "go", filepath.Join(root, "threadify-sdk-go"), ".go", grpcGoSmoke)
		if result["thread_id"] != created["thread_id"] {
			t.Fatalf("Go resumed a different thread: %v", result)
		}
	})
	t.Run("python", func(t *testing.T) {
		python := os.Getenv("THREADIFY_E2E_PYTHON")
		if python == "" {
			python = filepath.Join(root, "threadify-sdk-python", ".venv", "bin", "python")
		}
		if _, err := os.Stat(python); err != nil {
			t.Skip("set THREADIFY_E2E_PYTHON to Python with the SDK dependencies installed")
		}
		result := run(t, python, filepath.Join(root, "threadify-sdk-python"), ".py", grpcPythonSmoke)
		if result["thread_id"] != created["thread_id"] {
			t.Fatalf("Python resumed a different thread: %v", result)
		}
	})
	t.Run("browser_grants", func(t *testing.T) {
		result := run(t, "node", root, ".mjs", grpcBrowserSmoke)
		if result["status"] != "passed" {
			t.Fatalf("browser checks did not finish: %v", result)
		}
	})
}

const grpcNodeSmoke = `
import assert from 'node:assert/strict';
import { pathToFileURL } from 'node:url';
const { Threadify } = await import(pathToFileURL(process.env.THREADIFY_TEST_ROOT + '/threadify-sdk/src/index.js'));
const base = process.env.THREADIFY_ENGINE_URL;
const key = process.env.THREADIFY_TEST_API_KEY;
const name = 'grpc_' + process.env.THREADIFY_TEST_THREAD_KEY.replaceAll(/[^a-zA-Z0-9]/g, '_');
const source = 'const {rulebook, buildRule} = require("@threadify/rules"); module.exports = rulebook(' + JSON.stringify(name) + ', [buildRule("Accept received", {on: "received", check() {}})]);';
const response = await fetch(base + '/v1/rulebooks/sync', {
  method: 'POST', headers: {'Content-Type':'application/json', 'X-API-Key':key},
  body: JSON.stringify({source, compiled:source, publish:true})
});
assert.equal(response.status, 200, await response.text());
const connection = await Threadify.connect(base, key, 'grpc-node', {transport:'grpc'});
const legacy = await Threadify.connect(base, key, 'legacy-peer');
try {
  const thread = await connection.thread(process.env.THREADIFY_TEST_THREAD_KEY, {rulebook:name + ':1', refs:{transport:'grpc'}});
  const peer = await legacy.thread(process.env.THREADIFY_TEST_THREAD_KEY);
  assert.equal(peer.threadId, thread.threadId);
  const grant = await thread.can('received');
  assert.equal(grant.decision, 'allowed');
  const {result: step} = await thread.step('received', ctx => {
    ctx.addContext({source:'node'});
    ctx.waitFor();
    return ctx;
  });
  assert.ok(step.stepId);
  assert.equal((await peer.waitFor('received', {stepId:step.stepId})).decision, 'passed');
  const abort = new AbortController();
  const waiting = thread.waitFor('never-recorded', {timeout:5000, signal:abort.signal});
  setTimeout(() => abort.abort(), 30);
  await assert.rejects(waiting, error => error.code === 'THREADIFY_WAIT_CANCELLED');
  // Cancelling one RPC must leave the connection and later requests usable.
  await thread.addRefs({after_cancel:'ok'});
  console.log(JSON.stringify({thread_id:thread.threadId, rulebook:name + ':1'}));
} finally {
  await connection.close();
  await legacy.close();
}
`

const grpcGoSmoke = `package main
import (
  "context"
  "encoding/json"
  "fmt"
  "os"
  "time"
  threadify "github.com/ThreadifyDev/go-sdk"
)
func main() {
  if err := run(); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
}
func run() error {
  ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
  defer cancel()
  conn, err := threadify.Connect(ctx, os.Getenv("THREADIFY_ENGINE_URL"), os.Getenv("THREADIFY_TEST_API_KEY"), threadify.WithGRPC(), threadify.WithRequestTimeout(10*time.Second))
  if err != nil { return err }
  defer conn.Close()
  thread, err := conn.Thread(ctx, os.Getenv("THREADIFY_TEST_THREAD_KEY"))
  if err != nil { return err }
  if thread.ThreadID != os.Getenv("THREADIFY_TEST_THREAD_ID") { return fmt.Errorf("wrong resumed thread") }
  if err := thread.AddRefs(ctx, map[string]string{"go_rpc":"ok"}); err != nil { return err }
  if _, err := thread.WaitFor(ctx, "received", nil); err != nil { return err }
  if _, err := thread.Can(ctx, "received", nil); err != nil { return err }
  step, err := thread.Step("received").WithOptions(threadify.ReportOptions{WaitFor:true}).RunWithResult(ctx, func(sc *threadify.StepContext) error {
    sc.AddContext(map[string]any{"source":"go"})
    return nil
  })
  if err != nil { return err }
  if step.StepID == "" || step.Validation == nil || step.Validation.Decision != "passed" { return fmt.Errorf("missing Go validation") }
  return json.NewEncoder(os.Stdout).Encode(map[string]string{"thread_id":thread.ThreadID})
}
`

const grpcPythonSmoke = `
import asyncio
import json
import os
import time
from threadify import Threadify
async def main():
    conn = await Threadify.connect(os.environ['THREADIFY_ENGINE_URL'], os.environ['THREADIFY_TEST_API_KEY'], transport='grpc', service_name='grpc-python')
    try:
        thread = await conn.thread(os.environ['THREADIFY_TEST_THREAD_KEY'])
        assert thread.thread_id == os.environ['THREADIFY_TEST_THREAD_ID']
        await thread.add_refs({'python_rpc':'ok'})
        assert (await thread.wait_for('received')).decision == 'passed'
        await thread.can('received')
        async with thread.step('received', wait_for=True) as ctx:
            ctx.add_context({'source':'python'})
        step = ctx.result
        assert step.step_id and step.validation.decision == 'passed'
        print(json.dumps({'thread_id':thread.thread_id}))
    finally:
        closing = time.monotonic()
        await conn.close()
        assert time.monotonic() - closing < 2, 'close acknowledgement was lost'
asyncio.run(main())
`

// Node's fetch runs the real gRPC-Web wire protocol. Supplying Origin explicitly
// models browser requests; preflight assertions cover Engine CORS separately.
const grpcBrowserSmoke = `
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
const { ThreadifyBrowser } = await import(pathToFileURL(process.env.THREADIFY_TEST_ROOT + '/threadify-sdk/src/browser.js'));
const base = process.env.THREADIFY_ENGINE_URL;
const origin = new URL(base).origin;
const nativeFetch = globalThis.fetch;
globalThis.location = {origin, href:base + '/test'};
const threadKey = process.env.THREADIFY_TEST_THREAD_KEY + ':browser';
const mint = async () => {
  const response = await nativeFetch(base + '/v1/browser-tokens', {
    method:'POST', headers:{'Content-Type':'application/json', 'X-API-Key':process.env.THREADIFY_TEST_API_KEY},
    body:JSON.stringify({origin, actions:['startThread','recordThreadEvent','can','waitFor','addRefs'], thread_keys:[threadKey], thread_ids:[], ttl_seconds:300})
  });
  assert.equal(response.status, 201);
  return response.json();
};
const preflight = await nativeFetch(base + '/threadify.v1.ThreadifyService/Connect', {
  method:'OPTIONS', headers:{Origin:origin, 'Access-Control-Request-Method':'POST', 'Access-Control-Request-Headers':'content-type,x-grpc-web,x-threadify-session'}
});
assert.ok(preflight.ok);
assert.equal(preflight.headers.get('access-control-allow-origin'), origin);
assert.match(preflight.headers.get('access-control-allow-headers') || '', /x-threadify-session/i);
globalThis.fetch = (url, options = {}) => {
  assert.equal(options.credentials, 'omit');
  assert.equal(options.redirect, 'error');
  const headers = new Headers(options.headers);
  headers.set('Origin', origin);
  assert.equal(headers.has('X-API-Key'), false);
  return nativeFetch(url, {...options, headers});
};
const connection = await ThreadifyBrowser.connect(base, {transport:'grpc', getAccessToken:mint});
try {
  const {result: opened} = await connection.step(threadKey, 'received', ctx => {
    ctx.thread({rulebook:process.env.THREADIFY_TEST_RULEBOOK});
    ctx.addContext({source:'browser-by-key'});
    ctx.waitFor();
    return ctx;
  });
  assert.ok(opened.threadId && opened.stepId);
  await assert.rejects(connection.step(threadKey + ':denied', 'received', () => {}), /grant|denied|scope/i);
  const thread = await connection.thread(threadKey);
  assert.equal(thread.threadId, opened.threadId);
  await thread.can('received');
  const {result: step} = await thread.step('received', ctx => {
    ctx.addContext({source:'browser'});
    ctx.waitFor();
    return ctx;
  });
  assert.ok(step.stepId);
  assert.equal((await thread.waitFor('received', {stepId:step.stepId})).decision, 'passed');
  await assert.rejects(connection.thread(threadKey + ':denied'), /grant|denied|scope/i);
  await assert.rejects(thread.complete(), /grant|denied|scope/i);
  await thread.addRefs({scope_survived:'yes'});
  if (new URL(base).pathname === '/') {
    // Verify the same grant against the browser WebSocket handler. Node's
    // built-in WebSocket does not let the fixture supply a browser Origin.
    const WS = createRequire(process.env.THREADIFY_TEST_ROOT + '/threadify-sdk/package.json')('ws');
    globalThis.WebSocket = class extends WS {
      constructor(url) { super(url, { origin }); }
    };
    const socket = await ThreadifyBrowser.connect(base, {getAccessToken:mint});
    try {
      const {result} = await socket.step(threadKey, 'received', ctx => {
        ctx.addContext({source:'browser-websocket'});
        return ctx;
      });
      assert.equal(result.threadId, opened.threadId);
      await assert.rejects(socket.step(threadKey + ':denied', 'received', () => {}), /grant|denied|scope/i);
    } finally {
      await socket.close();
    }
    // The production HTTP server has a 30s write timeout for ordinary routes.
    // A valid browser wait must survive it and end at its own RPC deadline.
    const started = performance.now();
    await assert.rejects(thread.waitFor('never-recorded', {timeout:33000}),
      error => error.code === 'THREADIFY_WAIT_TIMEOUT');
    assert.ok(performance.now() - started >= 32000);
    await thread.addRefs({after_long_wait:'ok'});
  }
  console.log(JSON.stringify({status:'passed'}));
} finally {
  await connection.close();
  globalThis.fetch = nativeFetch;
}
`
