import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: {contents: "export * from './app/components/rulebooks/diff';", resolveDir: fileURLToPath(new URL('..', import.meta.url))},
  bundle: true, write: false, format: 'esm', platform: 'node',
});
const d = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

const v1 = `rulebook("refunds", [
  buildRule("cap", {
    on: "issue_refund",
    check({ step, violate }) {
      if (step.context.amount > 100) violate("too high");
    },
  }),
]);
`;
const v2 = `rulebook("refunds", [
  buildRule("cap", {
    on: "issue_refund",
    check({ step, violate }) {
      if (step.context.amount > 250) violate("too high");
    },
  }),
  buildRule("paid first", {
    on: "issue_refund",
    check({ thread, violate }) {
      if (!thread.succeeded("take_payment")) violate("not paid");
    },
  }),
]);
`;

test('a changed line shows as removed then added, with git-style line numbers', () => {
  const lines = d.diffLines(v1, v2);
  assert.deepEqual(d.diffStats(lines), {added: 7, removed: 1});
  const changed = lines.filter(l => l.type !== 'same');
  assert.deepEqual(changed[0], {type: 'del', text: '      if (step.context.amount > 100) violate("too high");', oldNo: 5});
  assert.deepEqual(changed[1], {type: 'add', text: '      if (step.context.amount > 250) violate("too high");', newNo: 5});
  // Unchanged lines keep both numbers, and the file's end lines up.
  // The old rule's closing lines stay matched, so the new rule is one added block.
  assert.deepEqual(lines.slice(6, 8).map(l => [l.type, l.oldNo, l.newNo]), [['same', 6, 6], ['same', 7, 7]]);
  assert.deepEqual(changed.slice(2).map(l => l.newNo), [8, 9, 10, 11, 12, 13]);
  assert.deepEqual(lines.at(-1), {type: 'same', text: ']);', oldNo: 8, newNo: 14});
});

test('the side-by-side view pairs the removed line with its replacement', () => {
  const rows = d.splitRows(d.diffLines(v1, v2));
  const changed = rows.filter(r => r.left?.changed || r.right?.changed);
  assert.equal(changed[0].left.no, 5);
  assert.equal(changed[0].right.no, 5);
  // Pure additions have nothing on the left.
  assert.ok(changed.slice(1).every(r => !r.left && r.right.changed));
  assert.equal(rows.length, 14);
});

test('identical and empty texts', () => {
  assert.deepEqual(d.diffStats(d.diffLines(v1, v1)), {added: 0, removed: 0});
  assert.deepEqual(d.diffLines('', 'a\nb'), [{type: 'add', text: 'a', newNo: 1}, {type: 'add', text: 'b', newNo: 2}]);
  assert.deepEqual(d.diffLines('a\r\nb\r\n', 'a\nb'), [{type: 'same', text: 'a', oldNo: 1, newNo: 1}, {type: 'same', text: 'b', oldNo: 2, newNo: 2}]);
});

test('long unchanged stretches fold away, keeping three lines of context', () => {
  const old = Array.from({length: 40}, (_, i) => `line ${i + 1}`).join('\n');
  const next = old.replace('line 20', 'line twenty');
  const segments = d.collapseUnchanged(d.diffLines(old, next), l => l.type !== 'same');
  assert.deepEqual(segments.map(s => [s.kind, s.items.length]), [['hidden', 16], ['shown', 8], ['hidden', 17]]);
  // Nothing changed: everything stays shown (the caller says there are no changes).
  assert.deepEqual(d.collapseUnchanged([1, 2], () => false).map(s => s.kind), ['shown']);
});
