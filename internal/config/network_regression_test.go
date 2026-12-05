//go:build unix

package config

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReviewCertificateReaderSupportsProjectedSecretSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "version-1"), 0700); err != nil {
		t.Fatal(err)
	}
	want := []byte("synthetic mounted certificate bytes")
	if err := os.WriteFile(filepath.Join(dir, "version-1", "ca.pem"), want, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("version-1", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/ca.pem", filepath.Join(dir, "ca.pem")); err != nil {
		t.Fatal(err)
	}
	got, err := readNetworkFile(filepath.Join(dir, "ca.pem"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("Kubernetes projected Secret symlink was rejected", err)
	}
	if _, err := readNetworkFile(dir); err == nil {
		t.Fatal("directory accepted as a certificate file")
	}
}

func TestReviewCertificateFIFORejectedWithoutWaitingForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-regular-secret")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readNetworkFile(path)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted as a certificate file")
		}
	case <-time.After(200 * time.Millisecond):
		// Rescue a blocking reader so a failed regression never leaks a goroutine.
		f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0600)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("blocked certificate reader failed to exit after rescue")
		}
		t.Fatal("certificate loading blocked waiting for a FIFO writer")
	}
}
