package notes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

const (
	noteDir = "notes" // complete files
	tempDir = "tmp"   // uploads in progress
)

var keyPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Network file systems do not guarantee that an open file stays readable after removal.
var networkFileSystems = map[uint32]string{
	0x6969: "NFS", 0x517b: "SMB", 0xff534d42: "CIFS", 0xfe534d42: "SMB2",
}

// content stores encrypted containers as files named by random keys.
type content struct {
	root           string
	quota, minFree int64
	step           func(name string) error
	free           func() (int64, error)

	mu       sync.Mutex
	stored   int64            // bytes in files that are not in flight
	inFlight map[string]int64 // reserved bytes of creations in progress
}

func openContent(opt Options, step func(string) error) (*content, error) {
	var fsInfo syscall.Statfs_t
	if err := syscall.Statfs(opt.ContentDir, &fsInfo); err != nil {
		return nil, fmt.Errorf("content directory: %w", err)
	}
	if name, ok := networkFileSystems[uint32(fsInfo.Type)]; ok { //nolint:gosec // magic numbers are 32-bit
		return nil, fmt.Errorf("content directory is on %s; a local file system is required", name)
	}
	c := &content{root: opt.ContentDir, quota: opt.Quota, minFree: opt.MinFree, step: step, inFlight: map[string]int64{}}
	c.free = func() (int64, error) {
		var st syscall.Statfs_t
		if err := syscall.Statfs(c.root, &st); err != nil {
			return 0, err
		}
		return int64(st.Bavail) * st.Bsize, nil //nolint:gosec // sizes of real disks fit
	}
	for _, dir := range []string{noteDir, tempDir} {
		if err := os.MkdirAll(filepath.Join(c.root, dir), 0o700); err != nil {
			return nil, fmt.Errorf("content directory: %w", err)
		}
	}
	if err := syncDir(c.root); err != nil {
		return nil, err
	}
	if _, err := c.scan(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *content) path(dir, key string) string { return filepath.Join(c.root, dir, key) }

// reserve claims space for a new file. settle must be called with the returned key.
func (c *content) reserve(size int64) (key string, err error) {
	var b [16]byte
	rand.Read(b[:]) // never fails
	key = hex.EncodeToString(b[:])

	c.mu.Lock()
	defer c.mu.Unlock()
	var pending int64
	for _, n := range c.inFlight {
		pending += n
	}
	if size > c.quota-c.stored-pending {
		return "", ErrStorageFull
	}
	free, err := c.free()
	if err != nil {
		return "", fmt.Errorf("free space: %w", err)
	}
	// Uploads in progress may not have used their space yet.
	if size > free-pending-c.minFree {
		return "", ErrStorageFull
	}
	c.inFlight[key] = size
	return key, nil
}

// settle replaces the reservation with the space actually used.
func (c *content) settle(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.inFlight, key)
	for _, dir := range []string{noteDir, tempDir} {
		if info, err := os.Stat(c.path(dir, key)); err == nil {
			c.stored += info.Size()
		}
	}
}

// write stores exactly size bytes durably under the key or leaves nothing complete.
func (c *content) write(ctx context.Context, key string, size int64, body io.Reader) (err error) {
	temp, final := c.path(tempDir, key), c.path(noteDir, key)
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return storageError(err)
	}
	renamed := false
	defer func() {
		f.Close()
		if err == nil {
			return
		}
		// Nothing refers to the file yet. If this fails, cleanup removes it.
		if renamed {
			os.Remove(final)
		} else {
			os.Remove(temp)
		}
	}()
	if err := c.step("create:opened"); err != nil {
		return err
	}
	// One byte more than announced is read to detect an oversized body.
	n, err := io.Copy(f, io.LimitReader(contextReader{ctx, body}, size+1))
	if err != nil {
		return storageError(err)
	}
	if n != size {
		return ErrIncomplete
	}
	if err := c.step("create:written"); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return storageError(err)
	}
	if err := f.Close(); err != nil {
		return storageError(err)
	}
	if err := c.step("create:synced"); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(temp, final); err != nil {
		return storageError(err)
	}
	renamed = true
	if err := c.step("create:renamed"); err != nil {
		return err
	}
	for _, dir := range []string{noteDir, tempDir} {
		if err := syncDir(filepath.Join(c.root, dir)); err != nil {
			return storageError(err)
		}
	}
	return c.step("create:stored")
}

// open returns a file that stays readable after it is removed.
func (c *content) open(key string, size int64) (*os.File, error) {
	if err := c.step("read:open"); err != nil {
		return nil, err
	}
	f, err := os.Open(c.path(noteDir, key))
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.Size() != size {
		err = fmt.Errorf("content has %d bytes, expected %d", info.Size(), size)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (c *content) remove(dir, key string) error {
	if err := c.step("remove"); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	path := c.path(dir, key)
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if _, ok := c.inFlight[key]; !ok {
		c.stored -= info.Size()
	}
	return nil
}

type file struct {
	dir, key string
	size     int64
	modified time.Time
	inFlight bool
}

// scan lists the files and corrects the accounted space.
func (c *content) scan() ([]file, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var files []file
	var stored int64
	for _, dir := range []string{noteDir, tempDir} {
		entries, err := os.ReadDir(filepath.Join(c.root, dir))
		if err != nil {
			return nil, fmt.Errorf("list contents: %w", err)
		}
		for _, e := range entries {
			if !keyPattern.MatchString(e.Name()) || !e.Type().IsRegular() {
				continue
			}
			info, err := e.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue // renamed or removed meanwhile
			}
			if err != nil {
				return nil, fmt.Errorf("list contents: %w", err)
			}
			_, inFlight := c.inFlight[e.Name()]
			if !inFlight {
				stored += info.Size()
			}
			files = append(files, file{dir, e.Name(), info.Size(), info.ModTime(), inFlight})
		}
	}
	c.stored = stored
	return files, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func storageError(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return ErrStorageFull
	}
	return fmt.Errorf("store content: %w", err)
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
