//go:build linux || darwin

package cromfs

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
	"github.com/MrJc01/crompressor/pkg/cromlib"
	"github.com/MrJc01/crompressor/pkg/format"
)

// CromFS represents the root of our sovereign deduplication filesystem.
// It intercepts file writes into .crom archives and serves transparent
// directory listing and reads from the underlying .crom pool.
type CromFS struct {
	MountPoint   string
	OutputPool   string // Where the actual .crom files are saved
	CodebookPath string // The L1 codebook
}

// Root returns the root Node of the filesystem.
func (f *CromFS) Root() (fs.Node, error) {
	return &Dir{
		FS:   f,
		Path: f.OutputPool,
	}, nil
}

// Dir implements fs.Node, fs.NodeStringLookuper, fs.HandleReadDirAller,
// fs.NodeCreater, and fs.NodeRemover for directories.
type Dir struct {
	FS   *CromFS
	Path string
}

func (d *Dir) Attr(ctx context.Context, a *fuse.Attr) error {
	a.Inode = 1
	a.Mode = os.ModeDir | 0755
	return nil
}

func (d *Dir) Lookup(ctx context.Context, name string) (fs.Node, error) {
	clean := filepath.Base(name)
	cromPath := filepath.Join(d.Path, clean+".crom")
	if _, err := os.Stat(cromPath); err != nil {
		if os.IsNotExist(err) {
			return nil, syscall.ENOENT
		}
		return nil, err
	}
	return &File{
		FS:   d.FS,
		Name: clean,
	}, nil
}

func (d *Dir) ReadDirAll(ctx context.Context) ([]fuse.Dirent, error) {
	entries, err := os.ReadDir(d.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []fuse.Dirent
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".crom") {
			continue
		}
		logicalName := strings.TrimSuffix(e.Name(), ".crom")
		out = append(out, fuse.Dirent{
			Name: logicalName,
			Type: fuse.DT_File,
		})
	}
	return out, nil
}

// Create handles the creation of a new file interceptor.
func (d *Dir) Create(ctx context.Context, req *fuse.CreateRequest, resp *fuse.CreateResponse) (fs.Node, fs.Handle, error) {
	if err := os.MkdirAll(d.Path, 0755); err != nil {
		return nil, nil, err
	}
	f := &File{
		FS:   d.FS,
		Name: filepath.Base(req.Name),
	}
	f.initStream()
	return f, f, nil
}

// Remove deletes the backing .crom file from the pool.
func (d *Dir) Remove(ctx context.Context, req *fuse.RemoveRequest) error {
	clean := filepath.Base(req.Name)
	cromPath := filepath.Join(d.Path, clean+".crom")
	if err := os.Remove(cromPath); err != nil {
		if os.IsNotExist(err) {
			return syscall.ENOENT
		}
		return err
	}
	return nil
}

// File implements fs.Node, fs.HandleWriter, fs.HandleFlusher, and fs.HandleReadAller.
type File struct {
	FS   *CromFS
	Name string

	mu     sync.Mutex
	pw     *io.PipeWriter
	waitCh chan error
}

func (f *File) cromPath() string {
	return filepath.Join(f.FS.OutputPool, filepath.Base(f.Name)+".crom")
}

func (f *File) Attr(ctx context.Context, a *fuse.Attr) error {
	a.Mode = 0644
	fp, err := os.Open(f.cromPath())
	if err != nil {
		return nil
	}
	defer fp.Close()

	// Read only the header to report the true uncompressed OriginalSize.
	var hdrBuf [format.HeaderSizeV8]byte
	n, err := io.ReadFull(fp, hdrBuf[:])
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil
	}
	if header, err := format.ParseHeader(hdrBuf[:n]); err == nil {
		a.Size = header.OriginalSize
	}
	return nil
}

// ReadAll transparently unpacks the backing .crom file so POSIX readers (cat, cp, etc.)
// see the exact original uncompressed content.
func (f *File) ReadAll(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	if f.pw != nil {
		f.pw.Close()
		<-f.waitCh
		f.pw = nil
	}
	f.mu.Unlock()

	tmpFile, err := os.CreateTemp("", "cromfs-read-*")
	if err != nil {
		return nil, fmt.Errorf("cromfs: create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()
	defer os.Remove(tmpPath)

	if err := cromlib.Unpack(f.cromPath(), tmpPath, f.FS.CodebookPath, cromlib.DefaultUnpackOptions()); err != nil {
		return nil, fmt.Errorf("cromfs: unpack %s: %w", f.Name, err)
	}
	return os.ReadFile(tmpPath)
}

func (f *File) initStream() {
	pr, pw := io.Pipe()
	f.pw = pw
	f.waitCh = make(chan error, 1)

	// Spin a goroutine that consumes the pipe using PackStream.
	go func() {
		outPath := f.cromPath()
		opts := cromlib.DefaultPackOptions()
		opts.UseACAC = true
		opts.ACACDelimiter = '\n'
		opts.ChunkSize = 128
		opts.Concurrency = 2

		log.Printf("CromFS: streaming write to %s", outPath)
		metrics, err := cromlib.PackStream(pr, outPath, f.FS.CodebookPath, opts)
		if err != nil {
			log.Printf("CromFS: error packing %s: %v", outPath, err)
			f.waitCh <- err
			return
		}

		log.Printf("CromFS: finished %s [Saved %d chunks, %d bytes -> %d bytes]", outPath, metrics.TotalChunks, metrics.OriginalSize, metrics.PackedSize)
		f.waitCh <- nil
	}()
}

// Write intercepts the standard POSIX write syscall and pumps it to the compressor.
func (f *File) Write(ctx context.Context, req *fuse.WriteRequest, resp *fuse.WriteResponse) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.pw == nil {
		f.initStream()
	}

	n, err := f.pw.Write(req.Data)
	resp.Size = n
	return err
}

// Flush signals the end of the file write and waits for the .crom file to finalize.
func (f *File) Flush(ctx context.Context, req *fuse.FlushRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.pw != nil {
		f.pw.Close()
		err := <-f.waitCh
		f.pw = nil
		return err
	}
	return nil
}

// Mount attaches the CromFS FUSE daemon to the mountpoint.
func Mount(mountPoint string, outputPool string, codebook string) error {
	if err := os.MkdirAll(outputPool, 0755); err != nil {
		return err
	}
	c, err := fuse.Mount(mountPoint, fuse.FSName("cromfs"), fuse.Subtype("cromfs"))
	if err != nil {
		return err
	}
	defer c.Close()

	log.Printf("CromFS interceptor mounted at %s (output: %s)", mountPoint, outputPool)

	filesys := &CromFS{
		MountPoint:   mountPoint,
		OutputPool:   outputPool,
		CodebookPath: codebook,
	}

	if err := fs.Serve(c, filesys); err != nil {
		return err
	}

	return nil
}
