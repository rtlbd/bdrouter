// Package mockupstream is a small OpenAI-compatible HTTP server whose behaviour
// is scripted per request by the test that calls it.
//
// # Scripting
//
// The last user message of a chat completion, or any text input of an embeddings
// request, may contain one directive:
//
//	[[mock:{"id":"ct-06-a","scenario":"error","status":500}]]
//
// Because the script travels inside message content, it survives a gateway that
// sits between the test and the mock. Without a directive the mock answers with
// the normal scenario. See [Directive] for the fields. A malformed or
// contradictory directive is answered with status 400 and the error type
// "mock_script_error", so that a typo can never look like a passing scenario.
//
// # Recording
//
// Every request outside /_mock/ is recorded, with its path as the client sent it,
// and can be read back:
//
//	GET    /_mock/requests[?id=…]   recorded requests, oldest first
//	DELETE /_mock/requests[?id=…]   forget them, and restart attempt counting
//	GET    /_mock/healthz           readiness
//
// Records live in memory only and are bounded in number and size. Credentials
// and bodies are recorded verbatim, so the mock must only ever see made-up ones.
//
// The mock shows how a client behaves towards an upstream that behaves like the
// mock. It proves nothing about any real provider.
package mockupstream
