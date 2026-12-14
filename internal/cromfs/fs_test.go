//go:build linux || darwin

package cromfs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"bazil.org/fuse"
	"github.com/MrJc01/crompressor/internal/trainer"
)

func TestCromFS_CreateWriteListAttrReadAndRemove(t *testing.T) {
	dir := t.TempDir()
	corpusDir := filepath.Join(dir, "corpus")
	poolDir := filepath.Join(dir, "pool")
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(poolDir, 0o755); err != nil {
		t.Fatal(err)
	}

	payload := bytes.Repeat([]byte("cromfs line 0123456789 hello world\n"), 200)
	if err := os.WriteFile(filepath.Join(corpusDir, "seed.txt"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	brainPath := filepath.Join(dir, "brain.cromdb")
	opts := trainer.DefaultTrainOptions()
	opts.InputDir = corpusDir
	opts.OutputPath = brainPath
	opts.ChunkSize = 128
	opts.MaxCodewords = 64
	if _, err := trainer.Train(opts); err != nil {
		t.Fatalf("trainer.Train: %v", err)
	}

	fsys := &CromFS{
		MountPoint:   filepath.Join(dir, "mnt"),
		OutputPool:   poolDir,
		CodebookPath: brainPath,
	}
	rootNode, err := fsys.Root()
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	rootDir := rootNode.(*Dir)
	ctx := context.Background()

	// Non-existent lookup must return ENOENT
	if _, err := rootDir.Lookup(ctx, "missing.txt"); err != syscall.ENOENT {
		t.Fatalf("expected ENOENT for missing file, got %v", err)
	}

	// Create, Write, Flush
	node, _, err := rootDir.Create(ctx, &fuse.CreateRequest{Name: "notes.txt"}, &fuse.CreateResponse{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f := node.(*File)
	wResp := &fuse.WriteResponse{}
	if err := f.Write(ctx, &fuse.WriteRequest{Data: payload}, wResp); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Flush(ctx, &fuse.FlushRequest{}); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// ReadDirAll must list "notes.txt"
	entries, err := rootDir.ReadDirAll(ctx)
	if err != nil {
		t.Fatalf("ReadDirAll: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "notes.txt" {
		t.Fatalf("ReadDirAll = %+v, want [notes.txt]", entries)
	}

	// Lookup + Attr must report original uncompressed size
	lookedUp, err := rootDir.Lookup(ctx, "notes.txt")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	var attr fuse.Attr
	if err := lookedUp.Attr(ctx, &attr); err != nil {
		t.Fatalf("Attr: %v", err)
	}
	if attr.Size != uint64(len(payload)) {
		t.Fatalf("Attr.Size = %d, want %d", attr.Size, len(payload))
	}

	// ReadAll must return exact original payload
	got, err := lookedUp.(*File).ReadAll(ctx)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("ReadAll mismatch: got %d bytes, want %d", len(got), len(payload))
	}

	// Remove must delete the backing .crom file
	if err := rootDir.Remove(ctx, &fuse.RemoveRequest{Name: "notes.txt"}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	entriesAfter, _ := rootDir.ReadDirAll(ctx)
	if len(entriesAfter) != 0 {
		t.Fatalf("expected empty dir after Remove, got %+v", entriesAfter)
	}
}
