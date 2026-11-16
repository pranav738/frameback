# HTTP API

[main.go](../cmd/api/main.go) creates a database pool and an `API` containing a
store. `API.Handler()` builds a standard Go HTTP multiplexer and returns it as an
`http.Handler`. The server calls the mux for each request; the mux invokes the
registered method through the `http.HandlerFunc` adapter.

## Endpoints

| Method and path | Behavior |
| --- | --- |
| `GET /healthz` | Returns 200 if the API can handle this request; no database check |
| `GET /readyz` | Pings PostgreSQL with a two-second timeout; returns 200 or 503 |
| `POST /v1/videos` | Registers metadata and one queued job; returns 201 and a Location header |
| `GET /v1/videos/{id}` | Returns video and job together; invalid UUID gives 400, missing row gives 404 |

POST accepts `original_filename` and `source_key` in a JSON object. It requires
`application/json`, limits the body to 8 KiB, rejects unknown fields and trailing
JSON, trims surrounding whitespace, and checks string lengths (1–255 and 1–1024
Unicode code points respectively). It decodes JSON into a local struct, then
passes the two values to `Store.Register`. No video bytes are accepted, and no
source object is verified. Every successful POST creates a new registration.

## Request and response flow

```text
client JSON → handler validation → store operation → PostgreSQL
client JSON ← writeJSON           ← Go result       ← decoded columns
```

`writeJSON` sets Content-Type, writes the HTTP status, and encodes a Go value
directly to the response writer. Copying the ResponseWriter interface does not
duplicate the underlying server response; the handler and helper use the same
response object.

## Contexts and errors

Registration and retrieval derive five-second contexts from the request context.
A deadline or client cancellation signals the driver to stop; it does not throw
an exception. The store returns errors explicitly. Retrieval handles
`pgx.ErrNoRows` as 404. Other store errors, including timeouts, currently reach
`internalError`: log details server-side and send a generic JSON 500 to the client.
Validation failures return 400, except an unsupported content type returns 415.

`defer cancel()` releases context resources when the handler returns. A context
does not automatically close arbitrary resources or roll back a transaction.

## Process lifecycle and current limits

Startup reads DATABASE_URL and HTTP_ADDR, opens a pool, and checks connectivity.
Ctrl+C or SIGTERM cancels the main context; shutdown stops accepting connections
and gives requests up to ten seconds to finish. The pool closes afterward.

There is no authentication, upload, transcoding, cancellation endpoint, or request
deduplication yet. Readiness checks database connectivity, not schema correctness.
See [store.md](store.md) for transactions and planned worker coordination.
