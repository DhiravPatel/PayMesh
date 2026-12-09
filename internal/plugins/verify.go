package plugins

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// FileSHA256 is the hex SHA-256 of a file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G703: the operator's plugins file names it
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Sign signs a file's SHA-256 for trusted_keys.
func Sign(key ed25519.PrivateKey, sha256Hex string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, SignatureMessage(sha256Hex)))
}

// verify checks a launched plugin's file before a launch: its pinned SHA-256 and its signature
// by a trusted key. It returns the file's SHA-256.
func (c *Config) verify(p Plugin) (string, error) {
	file := p.verifyFile()
	if !strings.ContainsRune(file, os.PathSeparator) {
		found, err := exec.LookPath(file)
		if err != nil {
			return "", err
		}
		file = found
	}
	sum, err := FileSHA256(file)
	if err != nil {
		return "", err
	}
	if p.SHA256 != "" && subtle.ConstantTimeCompare([]byte(sum), []byte(p.SHA256)) != 1 {
		return sum, fmt.Errorf("%s has SHA-256 %s, not the pinned %s", file, sum, p.SHA256)
	}
	if p.Signature == "" {
		return sum, nil
	}
	b, err := os.ReadFile(p.Signature)
	if err != nil {
		return sum, err
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return sum, fmt.Errorf("%s is not a base64 Ed25519 signature", p.Signature)
	}
	for _, k := range c.keys {
		if ed25519.Verify(k, SignatureMessage(sum), sig) {
			return sum, nil
		}
	}
	return sum, errors.New("the signature of " + file + " is not by a trusted key")
}
