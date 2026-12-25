# Gateway contract tests

These tests ask the pinned Bifrost image whether it behaves the way BDRouter's
design needs (CT-01 to CT-30, `docs/ARCHITECTURE.md` appendix B). They run the real
image with the real template `deploy/bifrost/config.json`; the upstream is
`tests/mock-upstream`. No provider is called: the network has no egress.

## Run

```
make test-contract              # The whole gate. Fails when a test has no result.
make test-contract GROUP=A      # One group: tests named TestA_...
make test-contract RUN=CT21     # Tests whose name matches.
```

Needs Docker. The images are pulled on first use, and the mock is built from this
tree. Only a run without a filter decides about the gate; with a filter the exit
status is that of the Go tests.

Output, in `tests/results/contract/` (not committed):

- `CT-nn.json`: one result per test, with the image digest and datasheet checksums.
- `summary.md`: the table of all results.
- `test.log`, `test-A.log`, `test-run.log`: the output of `go test`.
- `logs/`: container logs, saved only when something failed.

Several runs can go on at once: every Docker object has the run's own prefix and
label, and ports are chosen by Docker. The result files and `summary.md` are shared,
so do not run the same test twice at the same time.

A separate process removes the containers, networks, volumes and temporary files of a
run, also after a panic, a timeout or an interrupt. If the machine itself went down:
`docker ps -a --filter label=bdrouter.contract.run`.

## Groups

| Group | File | Tests |
|---|---|---|
| A | `group_a_test.go` | CT-01, 02, 03, 21 |
| B | `group_b_test.go` | CT-04, 05, 18, 20, 24 |
| C | `group_c_test.go` | CT-06, 09, 12, 26 |
| D | `group_d_test.go` | CT-07, 08, 10, 19, 25 |
| E | `group_e_test.go` | CT-11, 14, 22, 23, 28 |
| F | `group_f_test.go` | CT-13, 27 |
| G | `group_g_test.go` | CT-29, 30 |

All files are one Go package with build tag `contract`. To stay out of each other's
way: name tests `Test<Group>_CTnn_<Topic>`, start the name of every helper, type and
constant with the group letter in lower case (`aChat`), and edit only your own
entries of `dispositions.json`. `object` (`map[string]any`) is shared; it is declared
in `group_a_test.go`. If the harness lacks something, extend it without changing what
exists.

`lifecycle_test.go` has the extra tag `lifecycle` and is not part of the gate: its tests
fail on purpose, to check by hand that the harness cleans up after a panic or a timeout.

## A test

```go
//go:build contract

package contract

func TestB_CT04_Chat(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-04") // First: a test that is cut off then counts as inconclusive.
	s := harness.Base(t)

	id := harness.NewID()
	resp := s.Send(t, harness.Request{ID: id, Body: harness.ChatBody(mockupstream.Directive{ID: "ct04-chat"})})
	r.Equal("chat_succeeds", 200, resp.Status)
	r.Equal("one_upstream_request", 1, len(s.Mock.Requests(t, "ct04-chat")))
	row := s.Admin(t).Log(t, id, resp.SentAt)
	r.MeasureDuration("log_row_readable_after", row.Visible)
}
```

## Harness API

`go doc -all ./contract/harness` in `tests/` has every detail.

### Stacks

| Call | Use | Cost |
|---|---|---|
| `Base(t)` | The unchanged template, shared by all tests of the run. Leave it as you found it. | about 15 s, once |
| `Shared(t, name, opts)` | A variant that several tests only read | a few seconds, once |
| `New(t, opts)` | Your own stack: may be stopped, killed, reconfigured | a few seconds |
| `s.Reconfigure(t, opts)` | Replaces Bifrost on the same database, as a deployment does. `opts` replace the earlier ones; they do not add up. | about 1 s |
| `NewUnchecked`, `ReconfigureUnchecked` | For a configuration that may refuse to start; look at the returned `Boot` | |

Prefer one `New` and several `Reconfigure` to several `New`. A new stack starts with a
copy of the database that the base stack had after its first start. Set
`Options.EmptyDatabase` for a true first start (about 15 s, longer in parallel); it is
needed with another `BIFROST_ENCRYPTION_KEY`.

`Options`: `Patch` (`Add`, `Replace`, `Remove` with JSON pointers into the template),
`Env`, `UnsetEnv`, `Files` (mounted at `/app/variant/<name>`). Never write a whole
configuration by hand. `BuiltInProvider("openai", models...)` returns the patch that
declares a built-in provider backed by the mock and allows it on the virtual key; its
passthrough block is the empty one of the template. A test of another passthrough
block appends, for example,
`harness.Replace("/providers/openai/passthrough/allowed_routes", ...)`. Routes are
objects: `{"methods": [...], "path": "/v1/files"}`.

`s.Bifrost`, `s.Postgres` and `s.Mock.Container` have `Stop`, `Kill`, `Pause`, `Unpause`, `Start`,
`Restart`, `Logs` and `Exec`. `Stop` sends SIGTERM, `Kill` SIGKILL; a paused container keeps
its connections open but answers nothing. A shared stack refuses them.

`s.DB(t)` and `s.QueryStrings(t, sql, args...)` read Bifrost's database. The session is
read-only. Only tests may do this; Core never does.

### Requests

`Request` sends exactly the headers Core authors: `x-bf-vk`, `x-request-id`,
`traceparent`, the `x-bf-lh-*` labels and `Content-Type`. `Header` adds or replaces
one, and removes it when the value is empty. `Bare` starts without any. `Purpose` makes
a request that is not for a customer.

- `s.Send(t, req)` reads the whole answer. `Response` has `Status`, `Header`, `Body`,
  the exact `HeaderLines` and `Raw` bytes, `SentAt` and `Took`; `Get("usage.total_tokens")`
  reads the JSON body; `Answer()` is status, type and error type.
- `s.TrySend(ctx, req)` returns the error. The end of `ctx` closes the connection,
  which is how a client disconnect looks to Bifrost.
- `s.Open(t, req)` and `s.TryOpen(ctx, req)` return a `Stream` once the headers have
  arrived. `Next()` gives one event or comment with its arrival time and exact text,
  `ReadAll()` the rest, and `Close()` before the end is a disconnect. A connection that
  breaks gives an error other than `io.EOF`.
- `ChatBody`, `StreamBody` and `EmbeddingBody` take a mock directive (scenario, delays, error text,
  usage, `Steps` for retries, `RejectKeys`) and return a map to change as needed.

### What arrived, and what was logged

- `s.Mock.Requests(t, id)` returns the upstream requests with that directive id, with
  headers, body, key and times. Give every request its own directive id.
  `s.Mock.WaitRequest` waits for a condition such as a recorded disconnect.
- `s.Admin(t)` is a logged-in management session. `Do` sends any request, `Get` one that
  must succeed. `s.Login` tries a credential.
- `Admin.Log(t, requestID, sentAt)` waits for the finished log row. `Admin.WaitLog` has a
  timeout and a condition, and reports the times and statuses seen on the way.
- `Eventually(timeout, check)` polls. Use it instead of a sleep.

### Recording

| Call | Meaning |
|---|---|
| `Equal(name, want, observed)`, `Expect(name, ok, expected, observed)` | What the design needs |
| `Observe(name, value)` | "Establish what happens": recorded without a verdict |
| `Control(name, ok, expected, observed)` | Shows that the test can fail. If a control fails, the test is inconclusive or worse and cannot be dispositioned. |
| `Inconclusive(name, expected, reason)` | Could not be decided |
| `Measure`, `MeasureDuration` | Numbers |

## Rules

1. Assert what the design needs, not what Bifrost does. A contradiction is a `fail`.
2. Give every test a control: a variant in which the asserted behaviour is absent.
3. Observed values must be the same in every run. Record no ids, times or counts that
   vary; put numbers into measurements.
4. Run your group twice before you hand it over; both runs must agree.
5. Use `t.Parallel()`, except in tests that measure short times: starting stacks load
   every processor. Go runs the tests without `t.Parallel()` first, one by one.
6. Secrets are the development values (`dev-only-`, `sk-bf-dev-only-`).

## Dispositions

A failure that is understood goes into `dispositions.json`, under its test:

```json
{
  "check": "name_of_the_check",
  "outcome": "fail",
  "observed": {"old": 401},
  "consequence": "What this changes in the design.",
  "basis": "proposed"
}
```

`basis` is `predefined` when the consequence is the one of `docs/ARCHITECTURE.md` B.3 or
`docs/DEVELOPMENT_ROADMAP.md` 7.2, otherwise `proposed`, which means that the owner has
not agreed yet. The result stays `fail` and is marked as dispositioned. The Go test
passes only while the check fails with exactly this observed value. Another deviation
fails the test, and so does an entry that no longer applies.

## Facts that save time (v2.9.2)

- A log row can be read about 5 s after the request, because rows are written in
  batches. Until then the answer is 404.
- `GET /v1/models` answers 200 with an empty list to anyone, with or without a valid
  key. It shows nothing about a credential.
- Bifrost adds its own response headers, among them `X-Request-Id` and several
  `X-Bifrost-*`, and `extra_fields` in the body.
- For a secret given as `env.NAME`, the database holds the reference and not a
  ciphertext, although `encryption_status` says "encrypted".
- Routing rules apply although the request names its provider and model.
- Under `source_of_truth: "config.json"` a section decides only when it is in the file. The
  template declares the unused ones as empty, so use `Replace` to fill one.
- With the telemetry plugin, which the template switches off, a negative prompt or completion count
  in a non-streamed answer ends the process (CT-13). Without an entry for it the plugin is on.
- `s.DB(t)`, and with it `s.QueryStrings`, keeps a connection open until the end of the test,
  and PostgreSQL allows about 100. Do not call it in a loop; put the questions into one query.
- Changes to the client settings through `/api/config` need the complete
  `client_config`. An admin password set through the API needs an upper-case letter and
  a digit.
- The host name of a provider's base URL is resolved when it is set through the API.
- Tables worth knowing: `governance_virtual_keys`, `config_providers`, `config_keys`,
  `logs`, `routing_rules`, `sessions`, `governance_model_pricing`,
  `governance_model_parameters`.
- A row's `timestamp` is the start of its request. Rows that `GET /api/logs` returns leave out
  `error_details` and `attempt_trail`; the single row has them.
- A client disconnect is noticed within 500 ms, sooner when Bifrost is writing a stream. The
  row then has status `cancelled`.
- Without PostgreSQL, inference goes on, but a valid management session gets 401.
- What a provider gets depends on the name of the model (CT-29), at a custom provider too:
  `reasoning_effort` is replaced by the nearest word of a list, and for some names a forced
  `tool_choice` is removed. A built-in provider also loses `temperature` and `top_p` for the names
  of reasoning models. The answer says nothing about it.
- `parameters` of a tool are read and written again: keys that Bifrost does not know at the root
  of the schema are lost, structural keys are sorted, and numbers go through a float64. The names of
  properties keep their order. Core therefore writes the numbers in the form in which Bifrost does; those
  arrive as they were sent. The schema of `response_format` arrives with the same text (compared without
  white space).
- A number in the schema of `response_format` that a float64 cannot hold, such as `1e309`, is answered
  with 400, and no provider is called.
- `"content": null` of a message is removed.
- In an answer that is not a stream, every tool call has `index` 0. In a stream the index is right.
- A filter of `GET /api/logs` that Bifrost does not know or cannot read is ignored. Check the rows.
  Several values of one label are a JSON array: `metadata_purpose=["probe","canary"]`.
- Of the four ways to refuse a route, an undeclared provider has no `error_type`. An unreadable body
  gets the same answer.
