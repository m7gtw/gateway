package config

import (
	"strings"
	"testing"
)

func TestManagedCachePrivateSchemaCapsStaySeparate(t *testing.T) {
	if ValidateManagedCA(strings.Repeat(" ", 65537)) == nil {
		t.Fatal("managed CA exceeds own64KiB cap")
	}
	if cacheManagedCABytes != 65536 || cacheContentKeyBytes != 32 || cacheAddressLimit != 8 || cacheNamespaceMaxLength != 48 || cacheSlotOverhead != 1024 {
		t.Fatal("private schema invariant changed")
	}
	source := ManagedCacheSecrets{RedisURL: "redis://private.invalid:6379/0", ContentKey: make([]byte, 32)}
	c := (ManagedCacheBackend{Backend: "memory"}).Config(&source)
	if c.Managed != nil {
		t.Fatal("memory retained remote secrets")
	}
	r := (ManagedCacheBackend{Backend: "redis"}).Config(&source)
	r.Managed.ContentKey[0] = 1
	if source.ContentKey[0] != 0 {
		t.Fatal("secret alias")
	}
}
