# tsvsheet.api

> **A spreadsheet in plain text.** The sheet API as a Go module: the [tsvsheet edit language](https://github.com/tsvsheet/tsvsheet/blob/main/EDITS.md) over HTTP. One URL per document; method × media type selects the action. The program is `tsv serve api` in [tsvsheet.go](https://github.com/tsvsheet/tsvsheet.go); this repository has no command.

## Architecture

- [document](../document/) — `Port`, the document plane as an interface: `Get`, `Apply`, `Put`, `Delete`, each mutation conditioned on a revision. The sentinel errors and the path rule are here.
- [store](../store/): the `Port` over a directory, confined by `os.Root`. It holds canonical bytes only (`Document.Text()`), and a revision is their SHA-256. One lock covers the revision check and the staged write of a mutation. A write keeps the permissions of the file and follows a symbolic link in the root. The store evaluates nothing.
- [client](../client/) — the `Port` over HTTP. It folds each accepted batch itself and compares the revision with the one of the server.
- [api](../api/) — the HTTP surface. The document plane has GET/HEAD/PUT/POST/DELETE with strong `ETag`/`If-Match`, RFC 9457 problems, and `Idempotency-Key` replay. The change feed (SSE) has `changed`, `computed`, `reset` and `deleted` events, with `Last-Event-ID` replay from a bounded journal. The compute plane has the SPECIFICATION §9 vendor types and reference reads (`GET /{doc}!B7`).
- [server](../server/) — `RequireLoopback`, `LoopbackOnly` and `Serve`: the bind address, the `Host` header, and the stop.
- [observe](../observe/) — a decorator that logs and measures each request.
- [conformance](../conformance/) — the behaviours that every `Port` has. A test of a port calls `conformance.Run`.

## Non-negotiables

- **The source/computed rule is a hard safety rule.** `application/vnd.tsvsheet+tsv`, `text/tab-separated-values`, and `text/csv` mean _computed values_ (§9 importers ingest them values-only); source bytes are only ever served as `application/vnd.tsvsheet.doc+tsv`. A values `Accept` without the compute plane is `406`, never source.
- **One engine.** Every semantic act — canonicalization, op application, computation — is [go-tsvsheet](https://github.com/tsvsheet/go-tsvsheet). No parsing or evaluation is re-implemented here.
- **The document plane never evaluates an expression** — op application parses formulas for AST rewriting only. Compute is an additive, advertised capability (`Tsvsheet-Capabilities`).
- **The full gomatic Go gate applies:** `make check` is green. Aggregate coverage is 100%, and gocognit is 7 at most. Each package has its own `errs.Const` sentinels, with no `fmt.Errorf` or `errors.New` in production code. Receivers are values, except on the stateful types store, hub, turns and replay cache.
- **One turn per document.** A mutation, the record of its result and its feed events happen in one turn (`api/turns.go`). Do not move a broadcast out of the turn, or the feed loses its order.
- **No payload writes a line of its own.** Computed values go through `tsvsheet.WriteTSV`, which refuses a TAB or a line break. Do not join cells by hand.
