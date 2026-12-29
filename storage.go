package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Private files are always replaced atomically. The local volume is the trust
// boundary. A copied settings or snapshot file alone cannot disclose secrets.
type vault struct {
	dir   string
	aead  cipher.AEAD
	idKey []byte
	lock  *os.File
}

func openVault(dir string) (*vault, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "dash.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("数据目录已在使用: %w", err)
	}
	v := &vault{dir: dir, lock: lock}
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()
	key, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Stat(filepath.Join(dir, "settings.bin")); !errors.Is(e, os.ErrNotExist) {
			return nil, errors.New("缺少 master.key，请恢复完整数据目录")
		}
		key = make([]byte, 32)
		rand.Read(key)
		err = v.replace("master.key", key)
	}
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	v.aead, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("cpr-dash/public-ids/v1"))
	v.idKey = mac.Sum(nil)
	ok = true
	return v, nil
}
func (v *vault) replace(name string, data []byte) error {
	f, err := os.CreateTemp(v.dir, ".writing-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(v.dir, name)); err != nil {
		return err
	}
	dir, err := os.Open(v.dir)
	if err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}
func (v *vault) save(name string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return v.replace(name, v.aead.Seal(nil, nil, b, []byte(name)))
}
func (v *vault) load(name string, out any) error {
	b, err := os.ReadFile(filepath.Join(v.dir, name))
	if err != nil {
		return err
	}
	raw, err := v.aead.Open(nil, nil, b, []byte(name))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
func (v *vault) id(namespace, kind, raw string) string {
	h := hmac.New(sha256.New, v.idKey)
	fmt.Fprintf(h, "%s\x00%s\x00%s", namespace, kind, raw)
	return hex.EncodeToString(h.Sum(nil)[:12])
}
