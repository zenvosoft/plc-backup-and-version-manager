// Package files keeps program files on the disk under their SHA-256, so that
// equal files are stored once and damage can be found.
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ErrTooLarge is returned by Put for a file above the limit.
var ErrTooLarge = errors.New("the file is too large")

// Store is a folder with files.
type Store struct{ dir string }

// Open prepares the folder.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create file folder: %w", err)
	}
	return &Store{dir}, nil
}

func (s *Store) path(sha string) string {
	if len(sha) != 64 {
		return filepath.Join(s.dir, "none")
	}
	return filepath.Join(s.dir, sha[:2], sha)
}

// Put stores the content of r and waits until it is on the disk.
func (s *Store) Put(r io.Reader, limit int64) (sha string, size int64, err error) {
	tmp, err := os.CreateTemp(s.dir, "new-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name()) // does nothing after the rename
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, limit+1))
	if err == nil && size > limit {
		err = ErrTooLarge
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	sha = hex.EncodeToString(h.Sum(nil))
	target := s.path(sha)
	if s.Check(sha) == nil {
		return sha, size, nil // already here and intact
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", 0, err
	}
	return sha, size, os.Rename(tmp.Name(), target)
}

// Open opens a file for reading.
func (s *Store) Open(sha string) (*os.File, error) { return os.Open(s.path(sha)) }

// Read returns the content of a file and checks it.
func (s *Store) Read(sha string) ([]byte, error) {
	raw, err := os.ReadFile(s.path(sha))
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != sha {
		return nil, errors.New("the stored file is damaged")
	}
	return raw, nil
}

// Check reads a file and compares it with its fingerprint.
func (s *Store) Check(sha string) error {
	f, err := s.Open(sha)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		return errors.New("the content does not match its fingerprint")
	}
	return nil
}

// Remove deletes a file that nothing refers to.
func (s *Store) Remove(sha string) error {
	err := os.Remove(s.path(sha))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
