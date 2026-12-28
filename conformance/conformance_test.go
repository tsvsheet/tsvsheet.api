// The conformance table, run against both ports of this module.
//
// This is the artifact that makes the port real rather than decorative. The
// embedded adapter reaches a filesystem and the client adapter reaches an HTTP
// server, but a frontend holding either must observe the same results and the
// same sentinels — so the assertions below are shared verbatim, with no
// adapter-specific branches. A behaviour the two cannot share is a design
// flaw, and the honest place to discover it is here.
package conformance_test

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tsvsheet "github.com/tsvsheet/go-tsvsheet"

	"github.com/tsvsheet/tsvsheet.api/api"
	"github.com/tsvsheet/tsvsheet.api/client"
	"github.com/tsvsheet/tsvsheet.api/conformance"
	"github.com/tsvsheet/tsvsheet.api/document"
	"github.com/tsvsheet/tsvsheet.api/store"
)

// adapters are the Port implementations every behaviour below must satisfy.
// Each builder returns a port over a root seeded with the given documents.
var adapters = map[string]conformance.Factory{
	"embedded": embeddedPort,
	"client":   clientPort,
}

// embeddedPort is the in-process adapter: a confined store, no listener.
func embeddedPort(t *testing.T, files map[string]string) document.Port {
	t.Helper()
	return openStore(t, files)
}

// clientPort is the remote adapter, pointed at a live server over the same
// kind of store — so any difference the suite sees is the adapters', not the
// backing.
func clientPort(t *testing.T, files map[string]string) document.Port {
	t.Helper()
	handler := api.NewHandler(api.Config{
		Port:           openStore(t, files),
		Limits:         tsvsheet.DefaultLimits(),
		ComputeEnabled: api.WithComputePlane,
		Clock:          func() time.Time { return time.Unix(1_700_000_000, 0).UTC() },
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return client.New(client.BaseURL(server.URL), server.Client())
}

// openStore seeds a temp root and confines a store to it.
func openStore(t *testing.T, files map[string]string) *store.Store {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	st, err := store.Open(store.RootDir(dir), tsvsheet.DefaultLimits())
	require.NoError(t, err)
	return st
}

func TestConformance(t *testing.T) {
	for name, open := range adapters {
		t.Run(name, func(t *testing.T) { conformance.Run(t, open) })
	}
}

// TestEmbeddedPortBindsNoListener pins the owner's constraint that a frontend
// holding the embedded port needs no server: the store package must not reach
// HTTP at all. Import-level, because a runtime assertion would only prove that
// one code path stayed quiet.
func TestEmbeddedPortBindsNoListener(t *testing.T) {
	for _, pkg := range []string{"../document", "../store"} {
		source := readPackage(t, pkg)
		assert.NotContains(t, source, `"net/http"`, pkg+" must not import net/http")
		assert.NotContains(t, source, `"net"`+"\n", pkg+" must not import net")
	}
}

// readPackage concatenates a package's non-test Go sources.
func readPackage(t *testing.T, pkg string) string {
	t.Helper()
	entries, err := os.ReadDir(pkg)
	require.NoError(t, err)
	var all strings.Builder
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		content, readErr := os.ReadFile(filepath.Join(pkg, entry.Name()))
		require.NoError(t, readErr)
		_, _ = all.Write(content)
	}
	return all.String()
}

// TestConformanceARefusedWritePathIsMissingNotAServerFault pins that a path
// the filesystem will not accept reads as "not found" on the write side too,
// rather than blaming the server and disclosing that the escaping name exists.
func TestConformanceARefusedWritePathIsMissingNotAServerFault(t *testing.T) {
	for name, open := range adapters {
		t.Run(name, func(t *testing.T) {
			port := open(t, conformance.Seeded())
			_, _, err := port.Put(context.Background(), "a.tsvt/nested.tsvt", []byte("1\n"), document.ExpectAbsent())
			require.Error(t, err)
			assert.ErrorIs(t, err, document.ErrMissing)
			assert.NotContains(t, err.Error(), "mkdirat", "no syscall text reaches a caller")
		})
	}
}

// tightAdapters mirror adapters with a one-cell resident budget, so the
// over-budget refusal behaviour runs against both ports like every other
// behaviour (spec 018).
var tightAdapters = map[string]func(*testing.T, map[string]string) document.Port{
	"embedded": func(t *testing.T, files map[string]string) document.Port {
		return openTightStore(t, files)
	},
	"client": func(t *testing.T, files map[string]string) document.Port {
		handler := api.NewHandler(api.Config{
			Port:           openTightStore(t, files),
			Limits:         tightLimits(),
			ComputeEnabled: api.WithComputePlane,
			Clock:          func() time.Time { return time.Unix(1_700_000_000, 0).UTC() },
		})
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return client.New(client.BaseURL(server.URL), server.Client())
	},
}

// tightLimits is a one-cell resident budget; the seed is over it.
func tightLimits() tsvsheet.Limits {
	limits := tsvsheet.DefaultLimits()
	limits.ResidentCells = 1
	return limits
}

// openTightStore seeds a root and confines a one-cell-budget store to it.
func openTightStore(t *testing.T, files map[string]string) *store.Store {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	st, err := store.Open(store.RootDir(dir), tightLimits())
	require.NoError(t, err)
	return st
}

// TestOverBudgetDocumentRefusesAcrossAdapters pins the 018 contract on both
// ports identically: a stored document past the server's resident budget
// refuses reads as ErrDocTooLarge (the client reconstructs the same sentinel
// from the 413 document-too-large problem), and a client may not store a body
// the server could never load back — while an in-budget write on the same
// port still succeeds, so the budget is the only thing refusing.
func TestOverBudgetDocumentRefusesAcrossAdapters(t *testing.T) {
	t.Parallel()

	for name, build := range tightAdapters {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			port := build(t, conformance.Seeded()) // the 4-cell seed is over the 1-cell budget

			_, err := port.Get(context.Background(), "a.tsvt")
			assert.ErrorIs(t, err, tsvsheet.ErrDocTooLarge, "an over-budget stored document refuses reads")

			_, _, err = port.Put(context.Background(), "b.tsvt", []byte("1\t2\n3\t4\n"), document.ExpectAbsent())
			assert.ErrorIs(t, err, tsvsheet.ErrDocTooLarge, "an over-budget body refuses storage")

			_, _, err = port.Put(context.Background(), "c.tsvt", []byte("1\n"), document.ExpectAbsent())
			assert.NoError(t, err, "an in-budget write on the same port succeeds — only the budget refuses")
		})
	}
}

// TestTheSuiteRefusesABrokenPort runs the suite over each broken port in a second
// process, because a failure of the suite is the result that is wanted.
func TestTheSuiteRefusesABrokenPort(t *testing.T) {
	t.Parallel()

	for name, broken := range faults() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestABrokenPort$", "-test.v")
			run.Env = append(os.Environ(), faultVariable+"="+name)
			out, err := run.CombinedOutput()
			require.Error(t, err)
			for _, behaviour := range broken.refused {
				assert.Regexp(t, regexp.MustCompile(`--- FAIL: TestABrokenPort/`+behaviour+` `), string(out))
			}
			assert.NotContains(t, strings.ToLower(string(out)), "panic:")
		})
	}
}

// TestABrokenPort is the second process of the test above. Without a fault to run, it
// holds that the wrapper itself breaks nothing.
func TestABrokenPort(t *testing.T) {
	broken := faults()[os.Getenv(faultVariable)].port
	conformance.Run(t, func(t *testing.T, files map[string]string) document.Port {
		t.Helper()
		port := broken
		port.Port = openStore(t, files)
		return port
	})
}
