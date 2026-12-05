//go:build windows

package securefile

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The DACLs below are written in SDDL. Every one keeps SYSTEM, Administrators
// and the test's own user (trusted accounts) with full control, so the
// temporary directory can always be removed.

func processUserSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid.String()
}

func trustedACEs(t *testing.T, inherit string) string {
	u := processUserSID(t)
	return fmt.Sprintf("(A;%[1]s;FA;;;SY)(A;%[1]s;FA;;;BA)(A;%[1]s;FA;;;%[2]s)", inherit, u)
}

// object opens path itself, never what a link points to, to change its
// security descriptor.
func object(t *testing.T, path string, access uint32) windows.Handle {
	t.Helper()
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(path), access, shareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatalf("open %s: %v", filepath.Base(path), err)
	}
	return h
}

// setDACL replaces path's DACL with a protected one (nothing inherited).
func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatalf("SDDL %q: %v", sddl, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatalf("SDDL %q has no DACL: %v", sddl, err)
	}
	h := object(t, path, windows.WRITE_DAC|windows.READ_CONTROL)
	defer windows.CloseHandle(h)
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatalf("set DACL %q: %v", sddl, err)
	}
}

// tree makes dir/leaf/secret.pem with trusted-only DACLs on both directories
// and the file, and returns the three paths.
func tree(t *testing.T) (dir, leaf, file string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "mounted")
	leaf = filepath.Join(dir, "leaf")
	file = filepath.Join(leaf, "secret.pem")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	setDACL(t, dir, "D:P"+trustedACEs(t, "OICI"))
	setDACL(t, leaf, "D:P"+trustedACEs(t, "OICI"))
	setDACL(t, file, "D:P"+trustedACEs(t, ""))
	return dir, leaf, file
}

func wantUnsafe(t *testing.T, path, mention string) {
	t.Helper()
	_, err := Read(path, 1<<20)
	if !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Read must refuse as unsafe, got %v", err)
	}
	if mention != "" && !strings.Contains(err.Error(), mention) {
		t.Fatalf("error %q does not mention %q", err, mention)
	}
	if strings.Contains(err.Error(), filepath.Base(path)) || strings.Contains(err.Error(), filepath.Dir(path)) {
		t.Fatalf("error carries the path: %q", err)
	}
}

func wantRead(t *testing.T, path string) {
	t.Helper()
	got, err := Read(path, 1<<20)
	if err != nil || string(got) != "pem" {
		t.Fatalf("Read = %q, %v", got, err)
	}
}

func TestWindowsReadsFileProtectedForTrustedAccounts(t *testing.T) {
	_, _, file := tree(t)
	wantRead(t, file)
	// The same file through its \\?\ form and a relative path.
	wantRead(t, `\\?\`+file)
	t.Chdir(filepath.Dir(file))
	wantRead(t, "secret.pem")
}

func TestWindowsRefusesFileOthersMayChange(t *testing.T) {
	for name, ace := range map[string]string{
		"everyone write":              "(A;;FW;;;WD)",
		"users delete":                "(A;;SD;;;BU)",
		"authenticated users dac":     "(A;;WD;;;AU)",
		"users owner":                 "(A;;WO;;;BU)",
		"everyone generic all":        "(A;;GA;;;WD)",
		"users append":                "(A;;0x4;;;BU)",
		"guests attributes":           "(A;;0x100;;;BG)",
		"anonymous full":              "(A;;FA;;;AN)",
		"deny does not offset allow":  "(D;;FA;;;WD)(A;;FW;;;WD)",
		"callback allow is evaluated": "(XA;;FW;;;WD;(Member_of {SID(BA)}))",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, file := tree(t)
			setDACL(t, file, "D:P"+trustedACEs(t, "")+ace)
			wantUnsafe(t, file, "S-1-")
		})
	}
}

func TestWindowsAcceptsReadersAndInheritOnlyEntries(t *testing.T) {
	_, leaf, file := tree(t)
	// Anyone may read, as a 0644 file on Unix; inherit-only entries do not
	// apply to the directory that carries them.
	setDACL(t, file, "D:P"+trustedACEs(t, "")+"(A;;FR;;;WD)(A;;FR;;;BU)")
	setDACL(t, leaf, "D:P"+trustedACEs(t, "OICI")+"(A;OICIIO;FA;;;WD)")
	wantRead(t, file)
}

func TestWindowsDirectoryMayLetOthersCreateButNotReplace(t *testing.T) {
	_, leaf, file := tree(t)
	// BUILTIN\Users holds create-files/create-folders on folders under C:\ProgramData.
	setDACL(t, leaf, "D:P"+trustedACEs(t, "OICI")+"(A;CI;0x116;;;BU)")
	wantRead(t, file)
	for name, ace := range map[string]string{
		"delete child": "(A;;0x40;;;BU)",
		"delete":       "(A;;SD;;;WD)",
		"write dac":    "(A;;WD;;;AU)",
		"full control": "(A;;FA;;;BU)",
	} {
		t.Run(name, func(t *testing.T) {
			setDACL(t, leaf, "D:P"+trustedACEs(t, "OICI")+ace)
			wantUnsafe(t, file, "directory")
		})
	}
}

func TestWindowsChecksEveryDirectoryUpToTheRoot(t *testing.T) {
	dir, _, file := tree(t)
	// Only the grandparent is open: renaming it would replace the whole path.
	setDACL(t, dir, "D:P"+trustedACEs(t, "OICI")+"(A;;FA;;;WD)")
	wantUnsafe(t, file, "directory")
}

func TestWindowsRefusesNullDACL(t *testing.T) {
	_, _, file := tree(t)
	h := object(t, file, windows.WRITE_DAC|windows.READ_CONTROL)
	err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, nil, nil)
	windows.CloseHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, file, "no access control list")
}

// ownerOrSkip makes sid the owner of path itself. Naming another account as
// owner needs SeRestorePrivilege, which an elevated token holds but must
// enable; without it the test cannot build its case and is skipped with the
// reason. The Windows certification run fails on any skip.
func ownerOrSkip(t *testing.T, path, sid string) {
	t.Helper()
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeRestorePrivilege"), &luid); err != nil {
		t.Fatal(err)
	}
	privileges := windows.Tokenprivileges{PrivilegeCount: 1, Privileges: [1]windows.LUIDAndAttributes{{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}}}
	// A token without the privilege still "succeeds" here (ERROR_NOT_ALL_ASSIGNED);
	// SetSecurityInfo below is what tells.
	_ = windows.AdjustTokenPrivileges(token, false, &privileges, uint32(unsafe.Sizeof(privileges)), nil, nil)
	owner, err := windows.StringToSid(sid)
	if err != nil {
		t.Fatal(err)
	}
	h := object(t, path, windows.WRITE_OWNER|windows.READ_CONTROL)
	defer windows.CloseHandle(h)
	err = windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
	if errors.Is(err, windows.ERROR_INVALID_OWNER) || errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		t.Skip("setting another account as owner needs an elevated token with SeRestorePrivilege")
	}
	if err != nil {
		t.Fatalf("set owner %s: %v", sid, err)
	}
}

func TestWindowsRefusesUntrustedOwner(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		_, _, file := tree(t)
		ownerOrSkip(t, file, "S-1-5-32-545") // BUILTIN\Users
		wantUnsafe(t, file, "owned by S-1-5-32-545")
	})
	t.Run("directory", func(t *testing.T) {
		_, leaf, file := tree(t)
		ownerOrSkip(t, leaf, "S-1-5-32-545")
		wantUnsafe(t, file, "owned by S-1-5-32-545")
	})
	t.Run("administrators may own", func(t *testing.T) {
		_, _, file := tree(t)
		ownerOrSkip(t, file, "S-1-5-32-544")
		wantRead(t, file)
	})
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("creating symbolic links needs SeCreateSymbolicLinkPrivilege or Developer Mode")
		}
		t.Fatal(err)
	}
}

// junction needs no privilege, which is why a squatted one is the case to refuse.
func junction(t *testing.T, target, link string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
}

func TestWindowsRefusesLinkAsLastComponent(t *testing.T) {
	_, leaf, file := tree(t)
	link := filepath.Join(leaf, "link.pem")
	symlink(t, file, link)
	wantUnsafe(t, link, "reparse point")
	wantRead(t, file)
}

func TestWindowsRefusesHardLinks(t *testing.T) {
	_, leaf, file := tree(t)
	if err := os.Link(file, filepath.Join(leaf, "second-name.pem")); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, file, "hard links")
}

func TestWindowsResolvesDirectoryLinksAndChecksTheRealDirectories(t *testing.T) {
	dir, leaf, _ := tree(t)
	via := filepath.Join(dir, "via")
	symlink(t, leaf, via)
	path := filepath.Join(via, "secret.pem")
	wantRead(t, path)
	// The directory that really holds the file is open: refused through the link too.
	setDACL(t, leaf, "D:P"+trustedACEs(t, "OICI")+"(A;;0x40;;;WD)")
	// The real directory is also the link's target, so the configured-path
	// walk may name it first; either way the refusal is for Everyone's rights.
	wantUnsafe(t, path, "grants S-1-1-0")
}

func TestWindowsChecksTheLinkObjectsOfTheConfiguredPath(t *testing.T) {
	dir, leaf, _ := tree(t)
	via := filepath.Join(dir, "junction")
	junction(t, leaf, via)
	path := filepath.Join(via, "secret.pem")
	wantRead(t, path)
	// Another account may replace the junction itself: refused, though the
	// directories that really hold the file are protected (and unchanged).
	before := daclOf(t, leaf)
	setDACL(t, via, "D:P"+trustedACEs(t, "")+"(A;;SD;;;BU)")
	if daclOf(t, leaf) != before {
		t.Fatal("setting the junction's DACL changed its target")
	}
	wantUnsafe(t, path, "configured path")
	t.Run("junction made by another account", func(t *testing.T) {
		setDACL(t, via, "D:P"+trustedACEs(t, ""))
		ownerOrSkip(t, via, "S-1-5-32-545")
		wantUnsafe(t, path, "owned by S-1-5-32-545")
	})
}

func daclOf(t *testing.T, path string) string {
	t.Helper()
	h := object(t, path, windows.READ_CONTROL)
	defer windows.CloseHandle(h)
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func TestWindowsFollowsLinksInsideLinkTargets(t *testing.T) {
	dir, leaf, _ := tree(t)
	// dir\outer -> dir\middle\inner -> leaf: the middle folder and the inner
	// link appear only inside the outer link's target.
	middle := filepath.Join(dir, "middle")
	if err := os.Mkdir(middle, 0o700); err != nil {
		t.Fatal(err)
	}
	setDACL(t, middle, "D:P"+trustedACEs(t, "OICI"))
	inner := filepath.Join(middle, "inner")
	junction(t, leaf, inner)
	outer := filepath.Join(dir, "outer")
	junction(t, inner, outer)
	path := filepath.Join(outer, "secret.pem")
	wantRead(t, path)
	setDACL(t, middle, "D:P"+trustedACEs(t, "OICI")+"(A;;0x40;;;WD)")
	wantUnsafe(t, path, "configured path")
	setDACL(t, middle, "D:P"+trustedACEs(t, "OICI"))
	setDACL(t, inner, "D:P"+trustedACEs(t, "")+"(A;;WD;;;BU)")
	wantUnsafe(t, path, "configured path")
}

func TestWindowsResolvesRootedAndRefusesDriveRelativeLinkTargets(t *testing.T) {
	dir, leaf, _ := tree(t)
	// rooted -> \...\dir\inner (no volume), inner -> leaf. Only walking the
	// rooted target against the volume root reaches inner's own DACL.
	inner := filepath.Join(dir, "inner")
	junction(t, leaf, inner)
	rooted := filepath.Join(dir, "rooted")
	symlink(t, inner[len(filepath.VolumeName(inner)):], rooted)
	path := filepath.Join(rooted, "secret.pem")
	wantRead(t, path)
	setDACL(t, inner, "D:P"+trustedACEs(t, "")+"(A;;SD;;;BU)")
	wantUnsafe(t, path, "grants S-1-5-32-545")

	drive := filepath.Join(dir, "drive-relative")
	symlink(t, filepath.VolumeName(leaf)+"x", drive)
	// Windows itself may refuse to resolve a drive-relative target before the
	// link check runs (observed on Windows Server 2025); the file must never be
	// read, and a refusal by this package must name the reason.
	if _, err := Read(filepath.Join(drive, "secret.pem"), 1<<20); err == nil {
		t.Fatal("a drive-relative link target was read")
	} else if errors.Is(err, ErrUnsafe) && !strings.Contains(err.Error(), "drive-relative") {
		t.Fatalf("error %q does not mention %q", err, "drive-relative")
	}
}

func TestWindowsAcceptsOnlyOrdinaryPaths(t *testing.T) {
	for path, want := range map[string]bool{
		`C:\ProgramData\x.pem`: true, `\\?\C:\x.pem`: true, `\\server\share\x.pem`: true, `\\?\UNC\server\share\x.pem`: true,
		`\\.\NUL`: false, `\\.\C:\x.pem`: false, `\\?\GLOBALROOT\Device\Null`: false, `\\?\Global\GLOBALROOT\x`: false,
		`\\?\pipe\x`: false, `\\?\NUL`: false, `\\?\Volume{0}\x`: false, `\\localhost\pipe\x`: false,
		`\\?\UNC\localhost\pipe\x`: false, `\\server\mailslot\x`: false, `\\server\share`: false, `\\?\UNC\server`: false,
	} {
		if got := ordinaryPath(path); got != want {
			t.Errorf("ordinaryPath(%q) = %v, want %v", path, got, want)
		}
	}
	if !dotComponents(`\\?\C:\a\..\x.pem`) || !dotComponents(`\\?\C:\.\x.pem`) || dotComponents(`\\?\C:\a\x.pem`) || dotComponents(`C:\a\..\x.pem`) {
		t.Error(`dot components must be refused only in \\?\ paths, which GetFullPathName does not clean`)
	}
}

func TestWindowsRefusesDevicesAndPipesWithoutBlocking(t *testing.T) {
	name := fmt.Sprintf("gw-securefile-%d", time.Now().UnixNano())
	pipe, err := windows.CreateNamedPipe(windows.StringToUTF16Ptr(`\\.\pipe\`+name),
		windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE|windows.PIPE_WAIT, 4, 512, 512, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(pipe)
	_, _, file := tree(t)
	for _, path := range []string{
		"NUL", "CON", `\\.\NUL`, `\\.\pipe\` + name, `//./pipe/` + name, `\\localhost\pipe\` + name,
		`\\?\pipe\` + name, `\\?\UNC\localhost\pipe\` + name, `\\?\NUL`, `\\?\Global\GLOBALROOT\Device\Null`,
		`\??\` + file, `\\?\GLOBALROOT\Device\Null`, "",
	} {
		done := make(chan error, 1)
		go func() { _, err := Read(path, 1<<20); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%q must be refused", path)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%q blocked", path)
		}
	}
}
