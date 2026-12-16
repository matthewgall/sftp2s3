package server

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGenerateEd25519HostKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "host_ed25519_key")
	signer, err := generateHostKey(path, "ed25519")
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("expected ed25519 key, got %s", signer.PublicKey().Type())
	}

	loaded, err := loadHostKey(path)
	if err != nil {
		t.Fatalf("load ed25519 key: %v", err)
	}
	if !bytes.Equal(loaded.PublicKey().Marshal(), signer.PublicKey().Marshal()) {
		t.Fatal("loaded key does not match generated key")
	}
}

func TestGenerateRSAHostKeyDisablesSHA1(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "host_rsa_key")
	signer, err := generateHostKey(path, "rsa")
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoRSA {
		t.Fatalf("expected rsa key, got %s", signer.PublicKey().Type())
	}

	algSigner, ok := signer.(ssh.AlgorithmSigner)
	if !ok {
		t.Fatal("expected RSA signer to implement AlgorithmSigner")
	}
	if _, err := algSigner.SignWithAlgorithm(rand.Reader, []byte("data"), ssh.SigAlgoRSA); err == nil {
		t.Fatal("expected ssh-rsa (SHA-1) signature to be rejected")
	}
	if _, err := algSigner.SignWithAlgorithm(rand.Reader, []byte("data"), ssh.SigAlgoRSASHA2256); err != nil {
		t.Fatalf("expected rsa-sha2-256 signature to succeed: %v", err)
	}
}

func TestLoadHostKeyRSA(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "host_rsa_key")
	if _, err := generateHostKey(path, "rsa"); err != nil {
		t.Fatalf("generate: %v", err)
	}

	signer, err := loadHostKey(path)
	if err != nil {
		t.Fatalf("load rsa key: %v", err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoRSA {
		t.Fatalf("expected rsa, got %s", signer.PublicKey().Type())
	}

	algSigner, ok := signer.(ssh.AlgorithmSigner)
	if !ok {
		t.Fatal("expected AlgorithmSigner")
	}
	if _, err := algSigner.SignWithAlgorithm(rand.Reader, []byte("data"), ssh.SigAlgoRSASHA2256); err != nil {
		t.Fatalf("sign: %v", err)
	}
}

func TestLoadHostKeyInvalidPEM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad_key")
	if err := os.WriteFile(path, []byte("not a pem"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := loadHostKey(path)
	if err == nil {
		t.Fatal("expected error for invalid PEM")
	}
}

func TestGenerateHostKeyUnwritablePath(t *testing.T) {
	// Use a directory path as the destination so WriteFile fails.
	dir := t.TempDir()
	_, err := generateHostKey(dir, "ed25519")
	if err == nil {
		t.Fatal("expected error when host key path is unwritable")
	}
}

func TestGenerateRSAHostKeyUnwritablePath(t *testing.T) {
	dir := t.TempDir()
	_, err := generateHostKey(dir, "rsa")
	if err == nil {
		t.Fatal("expected error when rsa host key path is unwritable")
	}
}

func TestGenerateECDSAHostKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host_ecdsa_key")
	signer, err := generateHostKey(path, "ecdsa")
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoECDSA256 {
		t.Fatalf("key type=%q, want ecdsa-sha2-nistp256", signer.PublicKey().Type())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("key file not written: %v", err)
	}
	// Reloading the persisted key must yield the same public key.
	reloaded, err := loadHostKey(path)
	if err != nil {
		t.Fatalf("reload ecdsa key: %v", err)
	}
	if !bytes.Equal(reloaded.PublicKey().Marshal(), signer.PublicKey().Marshal()) {
		t.Fatal("reloaded key differs from generated key")
	}
}

func TestLoadHostKeysMultiple(t *testing.T) {
	dir := t.TempDir()
	ed := filepath.Join(dir, "host_ed25519_key")
	ec := filepath.Join(dir, "host_ecdsa_key")
	if _, err := generateHostKey(ed, "ed25519"); err != nil {
		t.Fatal(err)
	}
	if _, err := generateHostKey(ec, "ecdsa"); err != nil {
		t.Fatal(err)
	}
	signers, err := loadHostKeys(ed, "ed25519", []string{ec, ed, ""})
	if err != nil {
		t.Fatalf("loadHostKeys: %v", err)
	}
	if len(signers) != 2 {
		t.Fatalf("expected 2 de-duplicated signers, got %d", len(signers))
	}
	types := map[string]bool{}
	for _, s := range signers {
		types[s.PublicKey().Type()] = true
	}
	if !types[ssh.KeyAlgoED25519] || !types[ssh.KeyAlgoECDSA256] {
		t.Fatalf("expected ed25519 + ecdsa, got %v", types)
	}
}
