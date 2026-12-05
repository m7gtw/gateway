//go:build windows

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/securefile"
	"golang.org/x/sys/windows"
)

// The operator learns why a mounted CA was refused, without its path.
func TestWindowsNetworkCAFileOthersMayChangeIsRefusedWithReason(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")(A;;FW;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_WINDOWS_NETWORK_CA_FILE", path)
	_, err = Network{CAFileEnv: "TEST_WINDOWS_NETWORK_CA_FILE"}.TLSConfig()
	if !errors.Is(err, securefile.ErrUnsafe) || !strings.Contains(err.Error(), "network CA file") || !strings.Contains(err.Error(), "S-1-1-0") {
		t.Fatalf("want an unsafe-file refusal naming Everyone, got %v", err)
	}
	if strings.Contains(err.Error(), path) {
		t.Fatalf("error carries the path: %v", err)
	}
}
