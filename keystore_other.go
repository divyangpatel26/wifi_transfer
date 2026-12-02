//go:build !windows && !darwin

package main

import "path/filepath"

// No system secure storage is used here: the key file is readable only by this user.
func defaultKeyStore() keyStore {
	return fileKeyStore{path: filepath.Join(filepath.Dir(configPath()), "device-key.der")}
}
