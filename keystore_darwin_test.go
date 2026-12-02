//go:build darwin

package main

import (
	"os"
	"testing"
)

// Uses the real login Keychain with a throwaway item, so it only runs when asked:
// WT_KEYCHAIN_TEST=1 go test -run Keychain
func TestKeychainStore(t *testing.T) {
	if os.Getenv("WT_KEYCHAIN_TEST") == "" {
		t.Skip("set WT_KEYCHAIN_TEST=1 to test the macOS Keychain")
	}
	k := keychainStore{service: "com.wifitransfer.test", account: "device-identity-test"}
	k.delete()
	defer k.delete()
	if _, err := k.Load(); err != errKeyNotFound {
		t.Fatalf("empty keychain: %v", err)
	}
	i1, err := loadIdentity(k)
	if err != nil {
		t.Fatal(err)
	}
	i2, err := loadIdentity(k)
	if err != nil || i1.ID != i2.ID {
		t.Fatalf("identity not kept in the Keychain: %v", err)
	}
}
