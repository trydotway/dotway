package broker

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"runtime"
	"strings"
)

func loadKey(filename string) ([]byte, error) {
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filename)
		if err != nil {
			return nil, err
		}
		mode := info.Mode().Perm()
		if mode&0o007 != 0 || mode&0o020 != 0 {
			return nil, errors.New("privileged broker binding key permissions are too broad")
		}
	}
	raw, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	key := []byte(strings.TrimSpace(string(raw)))
	if len(key) < 32 {
		return nil, errors.New("privileged broker binding key is invalid")
	}
	return key, nil
}

func sign(key []byte, ts, nonce string, body []byte) string {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte(ts))
	_, _ = h.Write([]byte{'\n'})
	_, _ = h.Write([]byte(nonce))
	_, _ = h.Write([]byte{'\n'})
	_, _ = h.Write(body)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func nonce() (string, error) {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
