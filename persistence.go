package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	maxBindings = 4096
	maxAccounts = 256
	maxAliases  = 512
	maxFile     = 8 << 20
	magic       = "CPA-EQF-1\n"
)

func privateDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("scheduler requires a private, user-owned state directory")
	}
	return nil
}

func readPrivate(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > limit || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return nil, errors.New("invalid scheduler file permissions, type or size")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("scheduler file too large")
	}
	return b, err
}

func stateKey(dir string) ([]byte, error) {
	if err := privateDirectory(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "routing.key")
	key, err := readPrivate(path, 32)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		rand.Read(key)
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		_, err = f.Write(key)
		if err == nil {
			err = f.Sync()
		}
		if e = f.Close(); err == nil {
			err = e
		}
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid scheduler encryption key")
	}
	return key, nil
}

func (r *router) hash(text string) string {
	h := hmac.New(sha256.New, r.key)
	h.Write([]byte("session\x00" + text))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (r *router) codec() (cipher.AEAD, error) {
	block, err := aes.NewCipher(r.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (r *router) load() error {
	path := r.cfg.StateFile
	key, err := stateKey(filepath.Dir(path))
	if err != nil {
		return err
	}
	r.key = key
	raw, err := readPrivate(path, maxFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(raw, []byte(magic)) {
		return errors.New("unrecognized state, refusing to overwrite")
	}
	box, err := r.codec()
	if err != nil {
		return err
	}
	data, err := box.Open(nil, nil, raw[len(magic):], []byte(magic))
	if err != nil {
		return err
	}
	var saved state
	if err = json.Unmarshal(data, &saved); err != nil {
		return err
	}
	if len(saved.Bindings) > maxBindings || len(saved.Accounts) > maxAccounts || len(saved.Models) > maxAliases {
		return errors.New("state exceeds limits")
	}
	now := r.now()
	if saved.Mode == r.cfg.Mode {
		for k, b := range saved.Bindings {
			if b != nil && b.AuthID != "" && len(k) == 32 && !b.LastSeen.After(now) && now.Sub(b.LastSeen) <= r.cfg.TTL {
				r.st.Bindings[k] = b
			}
		}
	}
	for id, a := range saved.Accounts {
		if a != nil && id != "" && len(id) <= 512 && !a.WeeklyReset.After(now.Add(8*24*time.Hour)) && !a.FullUntil.After(now.Add(8*24*time.Hour)) && !a.AuthFailedAt.After(now) {
			for family, end := range a.ModelFullUntil {
				if family == "" || end.After(now.Add(8*24*time.Hour)) {
					delete(a.ModelFullUntil, family)
				}
			}
			r.st.Accounts[id] = a
		}
	}
	maps.Copy(r.st.Models, saved.Models)
	r.digest = sha256.Sum256(raw)
	return nil
}

func (r *router) save() error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	if r.loadErr != nil {
		return r.loadErr
	}
	r.mu.Lock()
	if !r.dirty {
		r.mu.Unlock()
		return nil
	}
	now := r.now()
	s := state{Mode: r.st.Mode, Bindings: map[string]*binding{}, Accounts: map[string]*account{}, Models: maps.Clone(r.st.Models)}
	for k, b := range r.st.Bindings {
		if now.Sub(b.LastSeen) > r.cfg.TTL {
			delete(r.st.Bindings, k)
			continue
		}
		v := *b
		s.Bindings[k] = &v
	}
	for k, a := range r.st.Accounts {
		v := *a
		v.ModelFullUntil = maps.Clone(a.ModelFullUntil)
		s.Accounts[k] = &v
	}
	path := r.cfg.StateFile
	r.dirty = false
	r.mu.Unlock()
	if err := r.persist(path, s); err != nil {
		r.mu.Lock()
		r.dirty = true
		r.mu.Unlock()
		return err
	}
	return nil
}

func (r *router) persist(path string, s state) error {
	dir := filepath.Dir(path)
	if err := privateDirectory(dir); err != nil {
		return err
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	current, err := readPrivate(path, maxFile)
	if errors.Is(err, os.ErrNotExist) {
		if r.digest != [32]byte{} {
			return errors.New("state removed")
		}
	} else if err != nil {
		return err
	} else if sha256.Sum256(current) != r.digest {
		return errors.New("scheduler state changed on disk")
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	box, err := r.codec()
	if err != nil {
		return err
	}
	sealed := box.Seal([]byte(magic), nil, raw, []byte(magic))
	if len(sealed) > maxFile {
		return fmt.Errorf("state exceeds %d bytes", maxFile)
	}
	f, err := os.CreateTemp(dir, ".routing-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(sealed)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	r.digest = sha256.Sum256(sealed)
	return lock.Sync()
}
