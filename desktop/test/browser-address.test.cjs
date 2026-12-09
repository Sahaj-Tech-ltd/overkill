'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const Module = require('node:module');

// browser-pane.cjs requires electron; stub it so the address rules can be tested in Node.
const load = Module._load;
Module._load = function (request, ...rest) { return request === 'electron' ? {} : load.call(this, request, ...rest); };
const {normalizeAddress} = require('../src/browser-pane.cjs');
Module._load = load;

test('browser addresses: local dev servers get http, sites get https, other schemes are refused', () => {
  assert.equal(normalizeAddress('localhost:3000'), 'http://localhost:3000/');
  assert.equal(normalizeAddress('127.0.0.1:5173/app'), 'http://127.0.0.1:5173/app');
  assert.equal(normalizeAddress('myapp.localhost'), 'http://myapp.localhost/');
  assert.equal(normalizeAddress('example.com/docs'), 'https://example.com/docs');
  assert.equal(normalizeAddress(' https://example.com '), 'https://example.com/');
  assert.equal(normalizeAddress('http://localhost:8080/x?y=1'), 'http://localhost:8080/x?y=1');
  for (const bad of ['javascript:alert(1)', 'file:///etc/passwd', 'data:text/html,hi', 'chrome://settings', 'mailto:a@b.c', 'how do i', '', 'intranet']) {
    assert.throws(() => normalizeAddress(bad), /web address|http and https/, bad);
  }
});
