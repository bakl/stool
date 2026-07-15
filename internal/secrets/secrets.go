// Package secrets implements an encrypted-at-rest password vault
// (~/.config/stool/secrets.enc) for optionally remembering ssh passwords
// when a host can't use key-based auth. The vault is never touched until
// the first time a password is actually saved or looked up — opening stool
// never prompts for a master password by itself.
package secrets

import (
	"github.com/bakl/stool/internal/cfgdir"

	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/scrypt"
)

var ErrWrongPassphrase = errors.New("wrong master password")

const (
	scryptN   = 1 << 15
	scryptR   = 8
	scryptP   = 1
	keyLen    = 32
	saltLen   = 16
	nonceSize = 12
)

type fileFormat struct {
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// Store is an in-memory handle to the decrypted vault contents. It holds the
// derived key only while unlocked during this process's lifetime; nothing
// beyond the encrypted file is ever persisted.
type Store struct {
	unlocked bool
	salt     []byte
	key      []byte
	data     map[string]string // domain host -> password
}

func New() *Store {
	return &Store{data: map[string]string{}}
}

func Path() (string, error) {
	base, err := cfgdir.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "secrets.enc"), nil
}

// Exists reports whether a vault file has already been created.
func Exists() (bool, error) {
	path, err := Path()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) Unlocked() bool {
	return s.unlocked
}

// Reset renames the existing vault file to a timestamped backup so a new
// vault can be created with a fresh master password. The old (encrypted)
// file is never deleted — if the original passphrase is later recalled, the
// backup can be renamed back. Returns the backup path, or "" if there was
// no vault to reset.
func Reset() (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return "", nil
	}
	bak := fmt.Sprintf("%s.bak-%d", path, time.Now().Unix())
	if err := os.Rename(path, bak); err != nil {
		return "", err
	}
	return bak, nil
}

// Create initializes a brand-new, empty vault encrypted with passphrase and
// writes it to disk. Use only when Exists() reported false.
func (s *Store) Create(passphrase string) error {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	key, err := scrypt.Key([]byte(passphrase), salt, scryptN, scryptR, scryptP, keyLen)
	if err != nil {
		return err
	}
	s.salt = salt
	s.key = key
	s.data = map[string]string{}
	s.unlocked = true
	return s.save()
}

// Unlock decrypts the existing vault file with passphrase. Returns
// ErrWrongPassphrase if the passphrase doesn't match.
func (s *Store) Unlock(passphrase string) error {
	path, err := Path()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var f fileFormat
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("parsing %s: %w", path, err)
	}
	salt, err := base64.StdEncoding.DecodeString(f.Salt)
	if err != nil {
		return err
	}
	nonce, err := base64.StdEncoding.DecodeString(f.Nonce)
	if err != nil {
		return err
	}
	ciphertext, err := base64.StdEncoding.DecodeString(f.Ciphertext)
	if err != nil {
		return err
	}
	key, err := scrypt.Key([]byte(passphrase), salt, scryptN, scryptR, scryptP, keyLen)
	if err != nil {
		return err
	}
	plaintext, err := decrypt(key, nonce, ciphertext)
	if err != nil {
		return ErrWrongPassphrase
	}
	var data map[string]string
	if err := json.Unmarshal(plaintext, &data); err != nil {
		return ErrWrongPassphrase
	}
	s.salt = salt
	s.key = key
	s.data = data
	s.unlocked = true
	return nil
}

func (s *Store) Get(host string) (string, bool) {
	if !s.unlocked {
		return "", false
	}
	pw, ok := s.data[host]
	return pw, ok
}

func (s *Store) Set(host, password string) error {
	if !s.unlocked {
		return errors.New("vault is locked")
	}
	s.data[host] = password
	return s.save()
}

func (s *Store) Delete(host string) error {
	if !s.unlocked {
		return errors.New("vault is locked")
	}
	delete(s.data, host)
	return s.save()
}

func (s *Store) save() error {
	plaintext, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	ciphertext, err := encrypt(s.key, nonce, plaintext)
	if err != nil {
		return err
	}
	f := fileFormat{
		Salt:       base64.StdEncoding.EncodeToString(s.salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ciphertext),
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	path, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func encrypt(key, nonce, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nil, nonce, plaintext, nil), nil
}

func decrypt(key, nonce, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, nil)
}
