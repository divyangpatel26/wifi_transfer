//go:build darwin

package main

/*
#cgo CFLAGS: -mmacosx-version-min=13.0
#cgo LDFLAGS: -framework Security -framework CoreFoundation -mmacosx-version-min=13.0
#include <stdlib.h>
#include <string.h>
#include <Security/Security.h>

static CFMutableDictionaryRef wt_kc_query(const char *service, const char *account) {
	CFMutableDictionaryRef q = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFStringRef s = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
	CFStringRef a = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
	CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
	CFDictionarySetValue(q, kSecAttrService, s);
	CFDictionarySetValue(q, kSecAttrAccount, a);
	CFRelease(s);
	CFRelease(a);
	return q;
}

// Returns errSecSuccess and a malloc'd copy of the secret, or an OSStatus.
static int wt_kc_load(const char *service, const char *account, void **out, int *outLen) {
	CFMutableDictionaryRef q = wt_kc_query(service, account);
	CFDictionarySetValue(q, kSecReturnData, kCFBooleanTrue);
	CFDictionarySetValue(q, kSecMatchLimit, kSecMatchLimitOne);
	CFTypeRef res = NULL;
	OSStatus st = SecItemCopyMatching(q, &res);
	CFRelease(q);
	if (st != errSecSuccess) return (int)st;
	CFDataRef d = (CFDataRef)res;
	*outLen = (int)CFDataGetLength(d);
	*out = malloc(*outLen);
	memcpy(*out, CFDataGetBytePtr(d), *outLen);
	CFRelease(res);
	return 0;
}

static int wt_kc_delete(const char *service, const char *account) {
	CFMutableDictionaryRef q = wt_kc_query(service, account);
	OSStatus st = SecItemDelete(q);
	CFRelease(q);
	return (int)st;
}

static int wt_kc_save(const char *service, const char *account, const void *data, int len) {
	CFMutableDictionaryRef q = wt_kc_query(service, account);
	SecItemDelete(q);
	CFDataRef d = CFDataCreate(NULL, data, len);
	CFDictionarySetValue(q, kSecValueData, d);
	CFDictionarySetValue(q, kSecAttrAccessible, kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly);
	CFStringRef label = CFStringCreateWithCString(NULL, "WiFi Transfer device key", kCFStringEncodingUTF8);
	CFDictionarySetValue(q, kSecAttrLabel, label);
	CFRelease(label);
	OSStatus st = SecItemAdd(q, NULL);
	CFRelease(d);
	CFRelease(q);
	return (int)st;
}
*/
import "C"

import (
	"fmt"
	"log"
	"path/filepath"
	"unsafe"
)

const errSecItemNotFound = -25300

// keychainStore keeps the device key in the user's login Keychain.
type keychainStore struct{ service, account string }

func defaultKeyStore() keyStore {
	return fallbackStore{
		primary:  keychainStore{service: "com.wifitransfer.mac", account: "device-identity"},
		fallback: fileKeyStore{path: filepath.Join(filepath.Dir(configPath()), "device-key.der")},
	}
}

func (k keychainStore) Load() ([]byte, error) {
	s, a := C.CString(k.service), C.CString(k.account)
	defer C.free(unsafe.Pointer(s))
	defer C.free(unsafe.Pointer(a))
	var out unsafe.Pointer
	var n C.int
	st := C.wt_kc_load(s, a, &out, &n)
	if st == errSecItemNotFound {
		return nil, errKeyNotFound
	}
	if st != 0 {
		return nil, fmt.Errorf("keychain read failed (OSStatus %d)", int(st))
	}
	defer C.free(out)
	return C.GoBytes(out, n), nil
}

func (k keychainStore) Save(b []byte) error {
	s, a := C.CString(k.service), C.CString(k.account)
	defer C.free(unsafe.Pointer(s))
	defer C.free(unsafe.Pointer(a))
	if st := C.wt_kc_save(s, a, unsafe.Pointer(&b[0]), C.int(len(b))); st != 0 {
		return fmt.Errorf("keychain write failed (OSStatus %d)", int(st))
	}
	return nil
}

func (k keychainStore) delete() {
	s, a := C.CString(k.service), C.CString(k.account)
	defer C.free(unsafe.Pointer(s))
	defer C.free(unsafe.Pointer(a))
	C.wt_kc_delete(s, a)
}

// fallbackStore uses the Keychain, and a user-only file if the Keychain is
// unavailable (e.g. a locked keychain in a headless session), so pairing
// still works. It logs when it falls back.
type fallbackStore struct {
	primary  keyStore
	fallback keyStore
}

func (f fallbackStore) Load() ([]byte, error) {
	b, err := f.primary.Load()
	if err == nil || err == errKeyNotFound {
		if err == errKeyNotFound {
			if fb, ferr := f.fallback.Load(); ferr == nil {
				return fb, nil
			}
		}
		return b, err
	}
	// Never treat a Keychain error (e.g. access denied) as "no key": that would
	// replace this device's identity and break every pairing.
	if fb, ferr := f.fallback.Load(); ferr == nil {
		log.Printf("Keychain unavailable (%v); using the key file instead", err)
		return fb, nil
	}
	return nil, err
}

func (f fallbackStore) Save(b []byte) error {
	if err := f.primary.Save(b); err != nil {
		log.Printf("Keychain unavailable (%v); saving the key to a file readable only by you", err)
		return f.fallback.Save(b)
	}
	return nil
}
