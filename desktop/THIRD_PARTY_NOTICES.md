# Third-party notices

## T3 Code

Parts of the agent hub's durable session support are adapted from T3 Code
(https://github.com/pingdotgg/t3code). The files that contain adapted or
closely translated code say so in a header comment:

- `src/hub-store.cjs` - event log, projections, command receipts and effect outbox in one transaction
- `src/hub-effects.cjs` - the effect worker
- `src/hub-durable.cjs` - restart continuation, runtime recovery, usage-limit recovery and usage-limit ingestion
- `src/process-records.cjs` - CLI process ownership records and orphan cleanup
- `src/cli-compat.cjs` - semver ranges and CLI compatibility ratings

The license:

```
MIT License

Copyright (c) 2026 T3 Tools Inc.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
