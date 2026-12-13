package remote

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func LoadOrCreateIdentity(stateDir string, allowCreate bool) (Identity, error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return Identity{}, err
	}
	filename := filepath.Join(stateDir, "identity.pem")
	raw, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) && allowCreate {
		_, privateKey, genErr := ed25519.GenerateKey(rand.Reader)
		if genErr != nil {
			return Identity{}, genErr
		}
		encoded, marshalErr := x509.MarshalPKCS8PrivateKey(privateKey)
		if marshalErr != nil {
			return Identity{}, marshalErr
		}
		raw = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})
		if err = writeExclusive(filename, raw, 0o600); errors.Is(err, os.ErrExist) {
			raw, err = os.ReadFile(filename)
		}
	}
	if err != nil {
		return Identity{}, err
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(filename)
		if statErr != nil {
			return Identity{}, statErr
		}
		if info.Mode().Perm()&0o077 != 0 {
			return Identity{}, errors.New("Dotway identity permissions are too broad")
		}
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return Identity{}, errors.New("invalid Dotway identity PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return Identity{}, errors.New("invalid Dotway identity key")
	}
	privateKey, ok := key.(ed25519.PrivateKey)
	if !ok {
		return Identity{}, errors.New("Dotway identity must use Ed25519")
	}
	publicKey := privateKey.Public().(ed25519.PublicKey)
	publicEncoded := base64.RawURLEncoding.EncodeToString(publicKey)
	sum := sha256.Sum256(publicKey)
	identity := Identity{
		PrivatePEM: string(raw),
		PublicKey:  publicEncoded,
		DeviceID:   "pc" + hex.EncodeToString(sum[:])[:18],
	}
	return bindIdentity(stateDir, identity, hex.EncodeToString(sum[:]))
}

func (i Identity) privateKey() (ed25519.PrivateKey, error) {
	block, _ := pem.Decode([]byte(i.PrivatePEM))
	if block == nil {
		return nil, errors.New("invalid Dotway identity PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	privateKey, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("Dotway identity must use Ed25519")
	}
	return privateKey, nil
}

func (i Identity) Sign(action string, fields ...string) (string, error) {
	privateKey, err := i.privateKey()
	if err != nil {
		return "", err
	}
	for _, value := range fields {
		if strings.ContainsAny(value, "\r\n") {
			return "", fmt.Errorf("invalid signed field")
		}
	}
	message := strings.Join(append([]string{"DOTB-V3-" + action}, fields...), "\n")
	signature := ed25519.Sign(privateKey, []byte(message))
	return base64.RawURLEncoding.EncodeToString(signature), nil
}
