import assert from 'node:assert/strict';
import test from 'node:test';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const output = await build({
  stdin: { contents: "export * from './app/lib/process-design'; export * from './app/lib/process-questions'; export * from './app/lib/process-intake';", resolveDir: fileURLToPath(new URL('..', import.meta.url)) },
  bundle: true, write: false, format: 'esm', platform: 'node',
});
const { canContinueIntake, intakeTitle, saveIntakeQuestion, saveIntakeAnswer, processResume, uploadProcessDocuments, processDesignAPI, ProcessDesignError, receiveProcess, receiveProcessProgress, taskReview, openProcessEditor, processChanges, artifactFilename, processAgentPrompt, processAgentLabel, userRequirement, recordProcessAnswer, confirmedDecisions } = await import(`data:text/javascript;base64,${Buffer.from(output.outputFiles[0].text).toString('base64')}`);

test('confirming an answer preserves it as evidence and shares it with every resource', () => {
  const value = { ...design().understanding, questions: ['Who handles escalations?', 'What starts a lookup?'], gaps: ['Connect Jira'], artifacts: [{ id: 'job', requirementIds: ['R1'] }, { id: 'policy', requirementIds: ['R1'] }] };
  const before = structuredClone(value);
  const next = recordProcessAnswer(value, 'question', value.questions[0], '  Support team  ');
  assert.deepEqual(value, before);
  assert.deepEqual(next.questions, ['What starts a lookup?']);
  assert.deepEqual(next.gaps, ['Connect Jira']);
  const decision = confirmedDecisions(next)[0];
  assert.equal(decision.answer, 'Support team');
  assert.equal(decision.question, 'Who handles escalations?');
  assert.equal(next.requirements.at(-1).sources[0], 'user-defined');
  assert.ok(next.artifacts.every(item => item.requirementIds.includes(decision.id)));
  // Server normalizes manual evidence to description after saving. Editing the
  // answer must retain its ID and mark the new value as a fresh correction.
  next.requirements.at(-1).sources = ['description'];
  const edited = recordProcessAnswer(next, 'question', decision.question, 'On-call support');
  assert.equal(edited.requirements.length, next.requirements.length);
  assert.equal(confirmedDecisions(edited)[0].id, decision.id);
  assert.deepEqual(edited.requirements.at(-1).sources, ['description', 'user-correction']);
  assert.ok(edited.artifacts.every(item => item.requirementIds.filter(id => id === decision.id).length === 1));
  const resolved = recordProcessAnswer(edited, 'gap', 'Connect Jira', 'Connected with the support service account');
  assert.deepEqual(resolved.gaps, []);
  assert.equal(confirmedDecisions(resolved)[1].kind, 'gap');
});

test('invalid or stale answers never remove an unresolved question', () => {
  const value = { ...design().understanding, questions: ['Who approves?'] };
  const before = structuredClone(value);
  for (const answer of ['', ' ', 'x'.repeat(3001)]) assert.throws(() => recordProcessAnswer(value, 'question', 'Who approves?', answer));
  assert.throws(() => recordProcessAnswer(value, 'question', 'Changed question?', 'A manager'), /changed/);
  assert.deepEqual(value, before);
});

const design = () => ({
  id: 'process-1', title: 'Supplier onboarding', description: 'Verify before activation', revision: 3,
  documents: [], artifacts: [{ id: 'verify', kind: 'job', name: 'verify_supplier', area: 'Operations', purpose: 'Verify registration', requirementIds: ['R1'], dependsOn: [], source: 'original source' }], receipts: [],
  understanding: { summary: 'Verify suppliers', process: 'Check registration then activate.', contracts: 'supplier_id', requirements: [{ id: 'R1', text: 'Verify first', sources: ['document-1:page-2'] }], artifacts: [], questions: [], gaps: [] },
  run: { id: 'run-1', phase: 'generation', status: 'running', tasks: [{ id: 'verify', role: 'jobs', label: 'Verify suppliers', status: 'running' }] }, updatedAt: '2026-12-11',
});

test('progress polling preserves unsaved edits, then blocks a stale source revision', () => {
  const original = design();
  const state = { ...openProcessEditor(original), dirty: true, working: { ...original, description: 'A user correction', artifacts: original.artifacts.map(item => ({ ...item, source: 'manual source edit' })) } };
  const progress = { ...original, run: { ...original.run, tasks: [{ ...original.run.tasks[0], status: 'completed' }] } };
  const polled = receiveProcess(state, progress);
  assert.equal(polled.working.description, 'A user correction');
  assert.equal(polled.working.artifacts[0].source, 'manual source edit');
  assert.equal(polled.remote.run.tasks[0].status, 'completed');
  assert.equal(polled.conflict, false);
  const changed = receiveProcess(polled, { ...progress, revision: 4, description: 'Agent correction' });
  assert.equal(changed.conflict, true);
  assert.equal(changed.baseRevision, 3);
  assert.equal(changed.working.description, 'A user correction');
  assert.equal(receiveProcess(changed, original), changed, 'an old response cannot roll the process back');
  const reloaded = openProcessEditor(changed.remote);
  assert.equal(reloaded.dirty, false);
  assert.equal(reloaded.baseRevision, 4);
  assert.equal(reloaded.working.description, 'Agent correction');
});

test('saving code changes sends exact base revision and only the changed source field', () => {
  const original = design();
  const state = { ...openProcessEditor(original), dirty: true, working: { ...original, artifacts: original.artifacts.map(item => ({ ...item, source: 'edited code' })) } };
  assert.deepEqual(processChanges(state), { revision: 3, artifacts: state.working.artifacts });
  assert.deepEqual(state.working.artifacts[0].requirementIds, ['R1']);
  assert.equal(processChanges(state).understanding, undefined, 'code edits do not silently change the approved understanding');
});

test('a clean editor accepts generated files and changing processes resets the editor', () => {
  const original = design();
  const next = { ...original, revision: 4, artifacts: [{ ...original.artifacts[0], source: 'generated' }] };
  assert.equal(receiveProcess(openProcessEditor(original), next).working.artifacts[0].source, 'generated');
  const other = { ...next, id: 'process-2' };
  assert.equal(receiveProcess({ ...openProcessEditor(original), dirty: true }, other).working.id, 'process-2');
});

test('lightweight progress updates avoid replacing source and expose only reviewer findings', () => {
  const original = design();
  const state = { ...openProcessEditor(original), dirty: true, working: { ...original, description: 'My unsaved correction' } };
  const progress = { id: original.id, revision: original.revision, updatedAt: 'later', run: { ...original.run, tasks: [{ id: 'review1', role: 'review_artifact', label: 'Check job', status: 'completed', result: { review: 'Add a timeout path.', source: 'private raw source' } }] } };
  const next = receiveProcessProgress(state, progress);
  assert.equal(next.working.description, 'My unsaved correction');
  assert.equal(next.remote.artifacts, original.artifacts);
  assert.equal(next.remote.run.tasks[0].status, 'completed');
  assert.equal(taskReview(next.remote.run.tasks[0]), 'Add a timeout path.');
  assert.equal(taskReview({ id: 'review_process', role: 'review_synthesis', result: { review: 'All resource contracts agree.' } }), 'All resource contracts agree.');
  assert.equal(taskReview({ role: 'analysis', result: { review: 'Not a reviewer result' } }), undefined);
  assert.equal(taskReview({ role: 'review_artifact', result: { source: 'code' } }), undefined);
  assert.equal(receiveProcessProgress(next, { ...progress, revision: 4 }), next, 'revision changes require a full read');
});

test('manual requirements carry explicit provenance and retain source evidence when corrected', () => {
  const added = userRequirement('Verify the supplier address');
  assert.match(added.id, /^requirement_/);
  assert.deepEqual(added.sources, ['user-defined']);
  assert.deepEqual(userRequirement('Verify the billing address', added).sources, ['user-defined']);
  const original = design().understanding.requirements[0];
  const corrected = userRequirement('Verify before approval', original);
  assert.equal(corrected.id, original.id);
  assert.deepEqual(corrected.sources, ['document-1:page-2', 'user-correction']);
  assert.deepEqual(userRequirement('Verify before any activation', corrected).sources, corrected.sources);
  assert.deepEqual(original.sources, ['document-1:page-2']);
});

test('process actions use session cookies, CSRF, and exact revisions without credentials in bodies', async () => {
  const saved = { fetch: globalThis.fetch, window: globalThis.window, document: globalThis.document, localStorage: globalThis.localStorage };
  const calls = [];
  globalThis.window = { location: { origin: 'https://engine.example' } };
  globalThis.document = { cookie: 'threadify_csrf_dev=csrf-value' };
  globalThis.localStorage = { removeItem() {} };
  globalThis.fetch = async (url, options) => { calls.push({ url, options }); return Response.json(design()); };
  try {
    await processDesignAPI.approve('a/b', 7);
    await processDesignAPI.apply('a/b', 8);
    await processDesignAPI.update('a/b', { revision: 8, description: 'Updated explanation' });
    assert.deepEqual(calls.map(call => call.url), ['https://engine.example/v1/process-designs/a%2Fb/approve', 'https://engine.example/v1/process-designs/a%2Fb/apply', 'https://engine.example/v1/process-designs/a%2Fb']);
    assert.deepEqual(JSON.parse(calls[0].options.body), { revision: 7 });
    assert.deepEqual(JSON.parse(calls[1].options.body), { revision: 8 });
    for (const call of calls) {
      assert.equal(call.options.credentials, 'include');
      assert.equal(call.options.headers['X-Threadify-CSRF'], 'csrf-value');
      assert.equal(call.options.headers.Authorization, undefined);
      assert.equal(call.options.headers['Content-Type'], 'application/json');
    }
    await processDesignAPI.upload('process-1', 8, new File(['process description'], 'process.txt', { type: 'text/plain' }));
    const upload = calls.at(-1);
    assert.ok(upload.options.body instanceof FormData);
    assert.equal(upload.options.body.get('revision'), '8');
    assert.equal(upload.options.body.get('file').name, 'process.txt');
    assert.equal(upload.options.headers['Content-Type'], undefined, 'the browser must supply the multipart boundary');
    await processDesignAPI.progress('process-1');
    assert.equal(calls.at(-1).url, 'https://engine.example/v1/process-designs/process-1?progress=1');
    globalThis.fetch = async () => Response.json({ message: 'Revision is stale' }, { status: 409 });
    await assert.rejects(processDesignAPI.update('process-1', { revision: 3, title: 'changed' }), error => error instanceof ProcessDesignError && error.status === 409 && /Revision is stale/.test(error.message));
  } finally { Object.assign(globalThis, saved); }
});

test('process actions invoke the process-design skill with only the action and saved ID', () => {
  for (const action of ['intake', 'analysis', 'generation', 'review']) {
    const prompt = processAgentPrompt(action, 'saved-id');
    assert.match(prompt, /^\$process-design /);
    assert.deepEqual(JSON.parse(prompt.slice('$process-design '.length)), { action, design_id: 'saved-id' });
  }
});

test('artifact filenames cannot escape the download folder', () => {
  assert.equal(artifactFilename({ name: '../../unsafe/name', kind: 'job' }), '.._.._unsafe_name.job.ts');
});

test('process action labels use names while internal prompts keep stable identifiers', () => {
  const name = 'Supplier onboarding';
  const id = '11111111-1111-4111-8111-111111111111';
  for (const phase of ['analysis', 'generation']) {
    assert.ok(processAgentLabel(phase, name).includes(name));
    assert.ok(!processAgentLabel(phase, name).includes(id));
    assert.ok(!processAgentLabel(phase, name).includes('design_id'));
    assert.ok(processAgentPrompt(phase, id).includes(id));
  }
});

test('plain-text HTTP failures retain their cause instead of reporting unreadable saves', async () => {
  const saved = { fetch: globalThis.fetch, window: globalThis.window, document: globalThis.document, localStorage: globalThis.localStorage };
  globalThis.window = { location: { origin: 'https://engine.example' } };
  globalThis.document = { cookie: '' };
  globalThis.localStorage = { removeItem() {} };
  try {
    for (const [status, expected] of [[404, /service is unavailable/], [403, /rejected access/], [503, /HTTP 503/]]) {
      globalThis.fetch = async () => new Response('plain-text failure', { status });
      await assert.rejects(processDesignAPI.create('Support lookup', 'Check Jira first.'), error =>
        error instanceof ProcessDesignError && error.status === status && expected.test(error.message) && !/unreadable/.test(error.message));
    }
    globalThis.fetch = async () => new Response('bad receipt', { status: 201 });
    await assert.rejects(processDesignAPI.create('Support lookup', 'Check Jira first.'), /Check saved processes before retrying/);
  } finally { Object.assign(globalThis, saved); }
});

test('saved summaries and full reviews resume at the same stage', () => {
  assert.equal(processResume({}).tab, 'sources');
  assert.deepEqual(processResume({ hasUnderstanding: true }), processResume({ understanding: {} }));
  assert.deepEqual(processResume({ hasUnderstanding: true }), { tab: 'understanding', label: 'Review understanding' });
  assert.deepEqual(processResume({ approval: {} }), { tab: 'understanding', label: 'Generate files' });
  assert.deepEqual(processResume({ artifactCount: 2 }), processResume({ artifacts: [{}, {}] }));
  assert.deepEqual(processResume({ artifactCount: 2, receipts: [{}] }), { tab: 'files', label: '1 of 2 resources created' });
  assert.deepEqual(processResume({ artifactCount: 2, receipts: [{}, {}] }), { tab: 'files', label: 'View created resources' });
});

test('resume points to work in progress and allows retry after a failed run', () => {
  const run = (phase, status) => ({ run: { phase, status } });
  assert.equal(processResume(run('analysis', 'running')).tab, 'understanding');
  assert.equal(processResume(run('generation', 'running')).tab, 'files');
  assert.deepEqual(processResume(run('analysis', 'failed')), { tab: 'sources', label: 'Continue analysis' });
  assert.deepEqual(processResume({ ...run('generation', 'failed'), approval: {} }), { tab: 'understanding', label: 'Continue generation' });
});

test('document uploads use successive saved revisions and stop on a partial failure', async () => {
  const upload = processDesignAPI.upload;
  const calls = [], accepted = [];
  processDesignAPI.upload = async (id, revision, file) => {
    calls.push([id, revision, file.name]);
    if (file.name === 'bad.pdf') throw new Error('Unreadable document');
    return { id, revision: revision + 1 };
  };
  try {
    const files = ['first.txt', 'bad.pdf', 'last.md'].map(name => new File(['source'], name));
    await assert.rejects(uploadProcessDocuments({ id: 'saved', revision: 1 }, files, p => accepted.push(p.revision)), /Unreadable/);
    assert.deepEqual(calls, [['saved', 1, 'first.txt'], ['saved', 2, 'bad.pdf']]);
    assert.deepEqual(accepted, [2]);
    const result = await uploadProcessDocuments({ id: 'saved', revision: 2 }, [files[2]]);
    assert.equal(result.revision, 3);
    await assert.rejects(uploadProcessDocuments(result, [{ name: 'big.txt', size: 10 * 1024 * 1024 + 1 }]), /10 MB/);
    assert.equal(calls.length, 3);
  } finally {
    processDesignAPI.upload = upload;
  }
});

test('onboarding derives a bounded title and resumes only intake drafts', () => {
  assert.equal(intakeTitle('A supplier signs up. Then…', []), 'A supplier signs up');
  assert.ok(Buffer.byteLength(intakeTitle('💡'.repeat(100), [])) <= 200);
  assert.equal(intakeTitle('', [{name: 'Purchases.pdf'}]), 'Purchases');
  assert.equal(canContinueIntake({}), true);
  for (const reviewed of [{hasUnderstanding:true}, {approval:{}}, {artifactCount:2}, {run:{status:'running'}}, {understanding:{}}]) {
    assert.equal(canContinueIntake(reviewed), false);
  }
});

test('question and answer writes use the same draft and advance the saved revision', async () => {
  const {update} = processDesignAPI;
  const writes = [];
  const question = {question:'Who handles refunds?', options:['Finance'], multiple:false};
  processDesignAPI.update = async (id, patch) => {
    writes.push([id, patch]);
    return {id, title:'Returns', revision:patch.revision + 1, intakeQuestion:patch.intakeQuestion};
  };
  try {
    const draft = {id:'returns', title:'Returns', revision:3};
    assert.equal(await saveIntakeQuestion(undefined, undefined, question), undefined);
    await assert.rejects(saveIntakeQuestion(draft, 'other', question), /another process/);
    const saved = await saveIntakeQuestion(draft, undefined, question);
    const answered = await saveIntakeAnswer(saved, 'Finance');
    assert.equal(answered.revision,5);
    assert.deepEqual(writes, [['returns',{revision:3,intakeQuestion:question}], ['returns',{revision:4,intakeAnswer:'Finance'}]]);
    processDesignAPI.update = async () => { throw new Error('stale revision'); };
    await assert.rejects(saveIntakeAnswer(saved, 'Another'), /stale revision/);
  } finally { processDesignAPI.update = update; }
});
