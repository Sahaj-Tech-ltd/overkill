'use strict';
// Run from the repository root: node --test "ide/vscode/test/*.test.js"
// The diff review flow with a stub vscode module: edits made to the proposed
// side in the diff view are what Accept sends back to the desktop.
const test = require('node:test');
const assert = require('node:assert/strict');
const Module = require('node:module');

class Uri {
  constructor(scheme, p, query) { this.scheme = scheme; this.path = p; this.query = query || ''; this.fsPath = p; }
  static from({scheme, path: p, query}) { return new Uri(scheme, p, query); }
  static file(p) { return new Uri('file', p, ''); }
  toString() { return `${this.scheme}:${this.path}${this.query ? `?${this.query}` : ''}`; }
}
class FileSystemError extends Error {
  static FileNotFound(uri) { const e = new FileSystemError(`not found ${uri}`); e.code = 'FileNotFound'; return e; }
  static NoPermissions(uri) { const e = new FileSystemError(`no permission ${uri}`); e.code = 'NoPermissions'; return e; }
}
const state = {choice: 'Accept', docs: [], tabs: [], closed: []};
const vscodeStub = {
  Uri, FileSystemError,
  FileType: {File: 1},
  FileChangeType: {Changed: 1},
  EventEmitter: class { constructor() { this.event = () => ({dispose() {}}); } fire() {} },
  workspace: {get textDocuments() { return state.docs; }},
  commands: {executeCommand: async () => {}},
  window: {
    showInformationMessage: async () => state.choice,
    tabGroups: {
      get all() { return [{tabs: state.tabs}]; },
      close: async tabs => { state.closed.push(...tabs); },
    },
  },
};
const load = Module._load;
Module._load = function (request, ...rest) { return request === 'vscode' ? vscodeStub : load.call(this, request, ...rest); };
const {OverkillClient, proposedFileSystem, PROPOSED_SCHEME} = require('../extension.js');
Module._load = load;

function client() {
  const c = new OverkillClient({subscriptions: []});
  c.sent = [];
  c.send = msg => c.sent.push(msg);
  return c;
}
// The diff view's editable right side, as VS Code would hold it.
function openEditor(c, text) {
  const [key] = [...c.proposed.keys()];
  const doc = {uri: {toString: () => key}, text, isDirty: true, saved: false, getText() { return this.text; }, async save() { this.saved = true; this.isDirty = false; }};
  state.docs = [doc];
  const [, query] = key.split('?');
  state.tabs = [{input: {modified: new Uri(PROPOSED_SCHEME, '/a.go', query)}}];
  return doc;
}
function reset() { state.docs = []; state.tabs = []; state.closed = []; }

test('Accept sends the proposed side as edited in the diff view, and closes its tab without a save prompt', async () => {
  reset();
  const c = client();
  state.choice = 'Accept';
  let doc;
  vscodeStub.commands.executeCommand = async () => { doc = openEditor(c, 'package a\n\nfunc A() int { return 2 } // edited\n'); };
  await c.showDiff({id: 'd1', path: '/nope/a.go', original: 'package a\n', proposed: 'package a\n\nfunc A() int { return 1 }\n'});
  assert.deepEqual(c.sent, [{type: 'diffResult', id: 'd1', accepted: true, text: 'package a\n\nfunc A() int { return 2 } // edited\n'}]);
  assert.equal(doc.saved, true, 'an edited proposed side is saved to memory before its tab closes');
  assert.equal(state.closed.length, 1);
  assert.equal(c.proposed.size, 0, 'the in-memory file is dropped after the answer');
  assert.equal(c.diffs.size, 0);
});

test('Accept without edits sends the proposed text; Reject sends no text', async () => {
  reset();
  vscodeStub.commands.executeCommand = async () => {};
  const c = client();
  state.choice = 'Accept';
  await c.showDiff({id: 'd2', path: '/nope/b.go', original: '', proposed: 'new file\n'});
  assert.deepEqual(c.sent.at(-1), {type: 'diffResult', id: 'd2', accepted: true, text: 'new file\n'});
  state.choice = undefined; // notification dismissed
  await c.showDiff({id: 'd3', path: '/nope/b.go', original: '', proposed: 'x\n'});
  assert.deepEqual(c.sent.at(-1), {type: 'diffResult', id: 'd3', accepted: false});
});

test('the proposed file system only reads and writes entries showDiff created', () => {
  const store = new Map();
  const fsp = proposedFileSystem(store);
  const uri = new Uri(PROPOSED_SCHEME, '/a.go', 'id=x&side=proposed');
  assert.throws(() => fsp.readFile(uri), e => e.code === 'FileNotFound');
  assert.throws(() => fsp.writeFile(uri, Buffer.from('x')), e => e.code === 'NoPermissions');
  store.set(uri.toString(), {bytes: Buffer.from('one'), ctime: 1, mtime: 1});
  assert.equal(Buffer.from(fsp.readFile(uri)).toString(), 'one');
  fsp.writeFile(uri, new TextEncoder().encode('two'));
  assert.equal(Buffer.from(fsp.readFile(uri)).toString(), 'two');
  assert.equal(fsp.stat(uri).size, 3);
  assert.throws(() => fsp.rename(uri), e => e.code === 'NoPermissions');
  assert.deepEqual(fsp.readDirectory(), []);
});
