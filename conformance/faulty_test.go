// The suite is a contract only if it refuses a port that breaks it. Each port below
// breaks one rule, and the suite must fail on the behaviours that state this rule.
package conformance_test

import (
	"context"
	"errors"

	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/document"
)

// faultVariable names the fault that a second run of this test binary has.
const faultVariable = "TSVSHEET_CONFORMANCE_FAULT"

// errOther is a refusal that says nothing of its cause.
var errOther = errors.New("refused")

// faulty is a port over a good one. A nil function leaves the good answer as it is.
type faulty struct {
	document.Port
	get    func(ctx context.Context, snap document.Snapshot, err error) (document.Snapshot, error)
	apply  func(good document.Port, applied document.Applied, err error) (document.Applied, error)
	put    func(good document.Port, w written) written
	delete func(good document.Port, err error) error
}

// written is the answer to a Put.
type written struct {
	err     error
	snap    document.Snapshot
	created document.Created
}

func (f faulty) Get(ctx context.Context, doc document.DocPath) (document.Snapshot, error) {
	snap, err := f.Port.Get(ctx, doc)
	if f.get == nil {
		return snap, err
	}
	return f.get(ctx, snap, err)
}

func (f faulty) Apply(
	ctx context.Context,
	doc document.DocPath,
	batch tsvsheet.Edits,
	expect tsvsheet.RevisionHex,
) (document.Applied, error) {
	applied, err := f.Port.Apply(ctx, doc, batch, expect)
	if f.apply == nil {
		return applied, err
	}
	return f.apply(f.Port, applied, err)
}

func (f faulty) Put(
	ctx context.Context,
	doc document.DocPath,
	body []byte,
	expect document.Expect,
) (document.Snapshot, document.Created, error) {
	snap, created, err := f.Port.Put(ctx, doc, body, expect)
	if f.put == nil {
		return snap, created, err
	}
	w := f.put(f.Port, written{snap: snap, created: created, err: err})
	return w.snap, w.created, w.err
}

func (f faulty) Delete(ctx context.Context, doc document.DocPath, expect tsvsheet.RevisionHex) error {
	err := f.Port.Delete(ctx, doc, expect)
	if f.delete == nil {
		return err
	}
	return f.delete(f.Port, err)
}

// overwrite replaces what a port holds at the seed's path, whatever its revision is.
func overwrite(good document.Port) {
	snap, err := good.Get(context.Background(), "a.tsvt")
	if err == nil {
		_, _, _ = good.Put(context.Background(), "a.tsvt", []byte("overwritten\n"), document.ExpectRev(snap.Rev))
	}
}

// otherOf keeps that a request was refused, and loses why.
func otherOf(err error) error {
	if err == nil {
		return nil
	}
	return errOther
}

// refusals are the behaviours that state a cause, by the method that refuses.
var (
	getRefusals    = []string{"missing", "refused-paths", "not-a-sheet", "delete"}
	applyRefusals  = []string{"apply-stale", "apply-base-conflict", "apply-refused-op", "apply-missing", "no-mutate"}
	putRefusals    = []string{"put-exists", "put-stale", "put-syntax", "zero-expect", "no-write", "not-a-sheet"}
	deleteRefusals = []string{"delete-stale", "delete-missing", "no-mutate"}
)

// fault is one broken rule, and the behaviours that must fail on it.
type fault struct {
	port    faulty
	refused []string
}

// faults are the broken ports by name.
func faults() map[string]fault {
	faults := answerFaults()
	for _, more := range []map[string]fault{causeFaults(), silenceFaults(), effectFaults()} {
		for name, broken := range more {
			faults[name] = broken
		}
	}
	return faults
}

// causeFaults refuse what they must, and do not say why.
func causeFaults() map[string]fault {
	return map[string]fault{
		"get refuses without a cause": {
			port: faulty{
				get: func(_ context.Context, snap document.Snapshot, err error) (document.Snapshot, error) {
					return snap, otherOf(err)
				},
			},
			refused: getRefusals,
		},
		"get does not say that the path is refused": {
			port: faulty{
				get: func(_ context.Context, snap document.Snapshot, err error) (document.Snapshot, error) {
					if errors.Is(err, document.ErrPath) {
						return snap, document.ErrMissing.With(nil)
					}
					return snap, err
				},
			},
			refused: []string{"refused-paths"},
		},
		"get reports a cancelled context without a cause": {
			port: faulty{
				get: func(ctx context.Context, snap document.Snapshot, err error) (document.Snapshot, error) {
					return snap, errors.Join(err, ctx.Err())
				},
			},
			refused: []string{"cancelled"},
		},
		"apply refuses without a cause": {
			port: faulty{
				apply: func(_ document.Port, applied document.Applied, err error) (document.Applied, error) {
					return applied, otherOf(err)
				},
			},
			refused: append([]string{"simultaneous"}, applyRefusals...),
		},
		"put refuses without a cause": {
			port: faulty{put: func(_ document.Port, w written) written {
				w.err = otherOf(w.err)
				return w
			}},
			refused: putRefusals,
		},
		"delete refuses without a cause": {
			port:    faulty{delete: func(_ document.Port, err error) error { return otherOf(err) }},
			refused: deleteRefusals,
		},
	}
}

// silenceFaults report success for a request that they refused.
func silenceFaults() map[string]fault {
	return map[string]fault{
		"get hides a refusal": {
			port: faulty{
				get: func(_ context.Context, snap document.Snapshot, _ error) (document.Snapshot, error) {
					return snap, nil
				},
			},
			refused: getRefusals,
		},
		"apply hides a refusal": {
			port: faulty{
				apply: func(_ document.Port, applied document.Applied, _ error) (document.Applied, error) {
					return applied, nil
				},
			},
			refused: append([]string{"simultaneous"}, applyRefusals...),
		},
		"put hides a refusal": {
			port: faulty{put: func(_ document.Port, w written) written {
				w.err = nil
				return w
			}},
			refused: putRefusals,
		},
		"delete hides a refusal": {
			port:    faulty{delete: func(document.Port, error) error { return nil }},
			refused: deleteRefusals,
		},
	}
}

// answerFaults do what they must, and describe it wrongly.
func answerFaults() map[string]fault {
	return map[string]fault{
		"get serves another text": {
			port: faulty{
				get: func(_ context.Context, snap document.Snapshot, err error) (document.Snapshot, error) {
					snap.Text = []byte("9\n")
					return snap, err
				},
			},
			refused: []string{"get", "canonicalize", "apply", "cancelled", "names"},
		},
		"get serves another revision": {
			port: faulty{
				get: func(_ context.Context, snap document.Snapshot, err error) (document.Snapshot, error) {
					snap.Rev = "other"
					return snap, err
				},
			},
			refused: []string{"get", "canonicalize"},
		},
		"apply names another base": {
			port: faulty{
				apply: func(_ document.Port, applied document.Applied, err error) (document.Applied, error) {
					applied.Old.Rev = "other"
					return applied, err
				},
			},
			refused: []string{"apply"},
		},
		"apply names another result": {
			port: faulty{
				apply: func(_ document.Port, applied document.Applied, err error) (document.Applied, error) {
					applied.New.Rev = "other"
					return applied, err
				},
			},
			refused: []string{"apply"},
		},
		"put names another revision": {
			port: faulty{put: func(_ document.Port, w written) written {
				w.snap.Rev = "other"
				return w
			}},
			refused: []string{"put-create", "put-replace"},
		},
		"put returns another text": {
			port: faulty{put: func(_ document.Port, w written) written {
				w.snap.Text = []byte("9\n")
				return w
			}},
			refused: []string{"put-create", "nil-body"},
		},
		"put mistakes a new document for an old one": {
			port: faulty{put: func(_ document.Port, w written) written {
				w.created = !w.created
				return w
			}},
			refused: []string{"put-create", "put-replace", "nil-body", "names"},
		},
	}
}

// effectFaults answer as they must, and leave another document behind.
func effectFaults() map[string]fault {
	return map[string]fault{
		"apply changes the document of a refused batch": {
			port: faulty{
				apply: func(good document.Port, applied document.Applied, err error) (document.Applied, error) {
					if err != nil {
						overwrite(good)
					}
					return applied, err
				},
			},
			refused: []string{"apply-stale", "no-mutate"},
		},
		"apply loses the change": {
			port: faulty{
				apply: func(good document.Port, applied document.Applied, err error) (document.Applied, error) {
					if err == nil {
						overwrite(good)
					}
					return applied, err
				},
			},
			refused: []string{"apply"},
		},
		"put changes the document of a refused request": {
			port: faulty{put: func(good document.Port, w written) written {
				if w.err != nil {
					overwrite(good)
				}
				return w
			}},
			refused: []string{"zero-expect", "no-write"},
		},
		"delete removes the document of a refused request": {
			port: faulty{delete: func(good document.Port, err error) error {
				if snap, readErr := good.Get(context.Background(), "a.tsvt"); err != nil && readErr == nil {
					_ = good.Delete(context.Background(), "a.tsvt", snap.Rev)
				}
				return err
			}},
			refused: []string{"delete-stale", "no-mutate"},
		},
		"apply lets nobody in": {
			port: faulty{
				apply: func(document.Port, document.Applied, error) (document.Applied, error) {
					return document.Applied{}, document.ErrPrecondition.With(nil)
				},
			},
			refused: []string{"apply", "simultaneous"},
		},
	}
}
