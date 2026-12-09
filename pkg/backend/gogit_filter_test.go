package backend

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/filter"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/protocol/packp"
	"github.com/go-git/go-git/v6/storage/memory"
	"go.uber.org/zap"
)

// commitStorage builds an in-memory storage whose HEAD points at a commit whose
// tree contains the given files. It returns the storage and the commit hash.
func commitStorage(t *testing.T, files map[string]string) (*memory.Storage, plumbing.Hash) {
	t.Helper()
	st := memory.NewStorage()
	if err := st.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))); err != nil {
		t.Fatal(err)
	}

	var entries []object.TreeEntry
	for name, content := range files {
		obj := st.NewEncodedObject()
		obj.SetType(plumbing.BlobObject)
		w, err := obj.Writer()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		hash, err := st.SetEncodedObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, object.TreeEntry{Name: name, Mode: 0100644, Hash: hash})
	}

	treeObj := st.NewEncodedObject()
	if err := (&object.Tree{Entries: entries}).Encode(treeObj); err != nil {
		t.Fatal(err)
	}
	treeHash, err := st.SetEncodedObject(treeObj)
	if err != nil {
		t.Fatal(err)
	}

	sig := object.Signature{Name: "t", Email: "t@t"}
	commit := &object.Commit{Author: sig, Committer: sig, Message: "test", TreeHash: treeHash}
	commitObj := st.NewEncodedObject()
	if err := commit.Encode(commitObj); err != nil {
		t.Fatal(err)
	}
	hash, err := st.SetEncodedObject(commitObj)
	if err != nil {
		t.Fatal(err)
	}
	return st, hash
}

func TestFilterCheckBlocksForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		t.Logf("filter server body=%q", body)
		if bytes.Contains(body, []byte("FORBIDDEN")) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("rejected"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	changes := []filter.FileChange{{
		Repo:    "acme/app.git",
		File:    "README",
		Ref:     "refs/heads/main",
		Handle:  "@alice",
		Content: "FORBIDDEN content\n",
	}}
	rules := []config.Rule{{Repos: []string{"*"}, Files: []string{"*"}, URL: srv.URL}}
	if err := filter.Check(context.Background(), zap.NewNop(), rules, changes); err == nil {
		t.Fatal("expected filter.Check to reject forbidden content")
	}
}

func TestWalkCommitFilesFindsFile(t *testing.T) {
	st, hash := commitStorage(t, map[string]string{"README": "FORBIDDEN content\n"})
	cmd := &packp.Command{Name: plumbing.NewBranchReferenceName("main"), New: hash}
	var files []string
	if err := walkCommitFiles(st, cmd, func(f *object.File) error {
		c, _ := f.Contents()
		t.Logf("file %q content=%q", f.Name, c)
		files = append(files, f.Name)
		return nil
	}); err != nil {
		t.Fatalf("walkCommitFiles: %v", err)
	}
	if len(files) != 1 || files[0] != "README" {
		t.Fatalf("expected [README], got %v", files)
	}
}
