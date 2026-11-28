'use strict';
// A fake chat backend for chat-controls tests: answers RPC methods from a
// table and records every call. Unknown methods fail like the Go server does.
function fakeChatBackend(methods) {
  const calls = [];
  return {
    credentials: {address: 'http://127.0.0.1:1', token: 'fixture'},
    streams: new Map(),
    home: '/fixture/backend',
    executable: '/fixture/bin/overkill',
    calls,
    options: [],
    async call(method, params, options) {
      calls.push([method, params]);
      if (options !== undefined) this.options.push([method, options]);
      if (!Object.hasOwn(methods, method)) throw new Error(`unknown method: ${method}`);
      return methods[method](params);
    },
    async get() { throw new Error('Backend HTTP 501.'); },
  };
}

// The table `overkill checkpoint list` prints (cmd/overkill/checkpoint_cmd.go).
function checkpointTable(rows) {
  const line = (id, created, reason) => `${id.padEnd(40)}  ${created.padEnd(20)}  ${reason}`;
  return [line('ID', 'CREATED', 'REASON'), '----------------------------------------  --------------------  ------', ...rows.map(row => line(...row))].join('\n') + '\n';
}

module.exports = {fakeChatBackend, checkpointTable};
