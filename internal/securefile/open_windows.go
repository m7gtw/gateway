//go:build windows

package securefile

// Windows has no mode bits, FIFOs or O_NONBLOCK; what plays their part is the
// file's security descriptor and the kind of object the handle names. A file
// is read only when all of these hold:
//
//   - The path, made absolute by GetFullPathName, is a drive (C:\), UNC
//     (\\server\share\) or \\?\C:\ / \\?\UNC\ path. Anything else, such as the
//     device namespace (\\.\, \\?\GLOBALROOT, \\?\pipe), \\?\Volume{...} or the
//     pipe and mailslot shares, is refused before anything is opened.
//   - The volume keeps access control lists (FILE_PERSISTENT_ACLS): on FAT,
//     exFAT or a share without ACLs every account may write anyway.
//   - The last component is opened without following it
//     (FILE_FLAG_OPEN_REPARSE_POINT) and must not be a reparse point, which
//     refuses symbolic links and junctions, and also cloud placeholders and
//     WOF-compressed files. The file must have one name: a hard link made in a
//     folder where others may create entries would pass every other check.
//   - The handle names a regular disk file: not a directory, a character
//     device (NUL, CON, COM1) or a pipe. Any pipe still reached is opened with
//     anonymous impersonation, so its server cannot act as the gateway.
//   - The file's owner is a trusted account, and its DACL grants no right that
//     changes the file (write, append, attributes, delete, DACL or owner) to any
//     other account. A NULL DACL (full access for everyone) fails.
//   - Every directory named in the path as configured, and every directory that
//     really holds the file once links resolve (GetFinalPathNameByHandle), up
//     to the root, has a trusted owner and grants no other account the rights
//     that replace an entry: delete, delete child, change the DACL or owner, or
//     full control. A directory link in the configured path is checked as the
//     link object itself, so a junction someone else created is refused, and
//     the path it points to is walked the same way, up to 8 links deep.
//     Creating new files, as BUILTIN\Users may in a folder under
//     C:\ProgramData, cannot replace an existing entry and is accepted.
//
// Trusted accounts are the gateway process's own user, LocalSystem,
// BUILTIN\Administrators and TrustedInstaller. OWNER RIGHTS and the CREATOR
// placeholders stand for the owner or match no one, so they are accepted too.
// Deny entries are ignored: they can only remove access, so ignoring them can
// refuse a file that is in fact protected, never accept one that is not.
// Reading is not restricted, as on Unix, where a mounted Secret is often 0644.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// Rights that change a file or its security descriptor. FILE_DELETE_CHILD
	// means nothing on a file but is part of FILE_ALL_ACCESS.
	fileChangeRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | fileDeleteChild | windows.DELETE | windows.WRITE_DAC |
		windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL
	// Rights over a directory that remove or rename an existing entry, or take
	// control of the directory.
	directoryReplaceRights = fileDeleteChild | windows.DELETE | windows.WRITE_DAC |
		windows.WRITE_OWNER | windows.GENERIC_ALL

	fileDeleteChild              = 0x40 // FILE_DELETE_CHILD
	accessAllowedCallbackACEType = 9    // ACCESS_ALLOWED_CALLBACK_ACE_TYPE: same layout as ACCESS_ALLOWED_ACE
	fileNameNormalized           = 0x0
	volumeNameDOS                = 0x0
	trustedInstallerSID          = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	// Never follow a link and never let a pipe server impersonate the gateway.
	openFlags = windows.FILE_FLAG_OPEN_REPARSE_POINT | windows.SECURITY_SQOS_PRESENT | windows.SECURITY_ANONYMOUS
	shareAll  = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
)

// Allowed-type ACEs whose layout is not ACCESS_ALLOWED_ACE: compound (4),
// object (5) and callback object (11). Files do not use them; one found is
// refused rather than misread.
var unsupportedAllowedACETypes = map[uint8]bool{4: true, 5: true, 11: true}

type trustedSIDs struct {
	owners  []*windows.SID // may own the file or a directory above it
	holders []*windows.SID // may additionally hold change rights in an ACE
}

// trustedAccounts is computed per read: a read is rare (boot, a reload, a
// secret every 10 s) and a transient token error must not stick.
func trustedAccounts() (trustedSIDs, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return trustedSIDs{}, err
	}
	process, err := user.User.Sid.Copy()
	if err != nil {
		return trustedSIDs{}, err
	}
	var t trustedSIDs
	t.owners = append(t.owners, process)
	for _, kind := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		sid, err := windows.CreateWellKnownSid(kind)
		if err != nil {
			return trustedSIDs{}, err
		}
		t.owners = append(t.owners, sid)
	}
	installer, err := windows.StringToSid(trustedInstallerSID)
	if err != nil {
		return trustedSIDs{}, err
	}
	t.owners = append(t.owners, installer)
	t.holders = append(t.holders, t.owners...)
	// OWNER RIGHTS (S-1-3-4) applies to the owner, already required to be
	// trusted; CREATOR OWNER/GROUP only matter in inheritable entries.
	for _, s := range []string{"S-1-3-4", "S-1-3-0", "S-1-3-1"} {
		sid, err := windows.StringToSid(s)
		if err != nil {
			return trustedSIDs{}, err
		}
		t.holders = append(t.holders, sid)
	}
	return t, nil
}

func contains(list []*windows.SID, sid *windows.SID) bool {
	for _, s := range list {
		if s.Equals(sid) {
			return true
		}
	}
	return false
}

func unsafeFile(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsafe}, args...)...)
}

func fullPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFullPathName(name, uint32(len(buf)), &buf[0], nil) // #nosec G115 -- buf is MAX_PATH, then at most 1<<15 elements (checked below)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		if n > 1<<15 {
			return "", errors.New("path too long")
		}
		buf = make([]uint16, n)
	}
}

// ordinaryPath accepts only the absolute forms that name a file on a drive or
// a share. A UNC share named pipe or mailslot is the IPC namespace.
func ordinaryPath(full string) bool {
	p := strings.ToLower(full)
	drive := func(s string) bool { return len(s) >= 3 && s[0] >= 'a' && s[0] <= 'z' && s[1] == ':' && s[2] == '\\' }
	share := func(s string) bool {
		parts := strings.SplitN(s, `\`, 3)
		return len(parts) == 3 && parts[0] != "" && parts[0] != "." && parts[0] != "?" && parts[1] != "" &&
			parts[1] != "pipe" && parts[1] != "mailslot" && parts[2] != ""
	}
	switch {
	case strings.HasPrefix(p, `\\?\unc\`):
		return share(p[len(`\\?\unc\`):])
	case strings.HasPrefix(p, `\\?\`):
		return drive(p[len(`\\?\`):])
	case strings.HasPrefix(p, `\\`):
		return share(p[2:])
	default:
		return drive(p)
	}
}

func open(path string) (*os.File, error) {
	if path == "" {
		return nil, errors.New("empty path")
	}
	full, err := fullPath(path)
	if err != nil || !ordinaryPath(full) || dotComponents(full) {
		return nil, errors.New("not an ordinary file path")
	}
	t, err := trustedAccounts()
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(full)
	if err != nil {
		return nil, err
	}
	// Sharing write and delete lets an operator rotate the file while it is read.
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.READ_CONTROL, shareAll, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|openFlags, 0)
	if err != nil {
		return nil, err
	}
	if err := checkFile(h, full, t); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func checkFile(h windows.Handle, full string, t trustedSIDs) error {
	kind, err := windows.GetFileType(h)
	if err != nil || kind != windows.FILE_TYPE_DISK {
		return errors.New("not a disk file")
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return unsafeFile("the path names a reparse point (a symbolic link, junction, cloud placeholder or compressed file)")
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return errors.New("not a regular file")
	}
	if info.NumberOfLinks > 1 {
		return unsafeFile("the file has %d names (hard links)", info.NumberOfLinks)
	}
	if err := checkHandleDescriptor(h, t, fileChangeRights, "the file"); err != nil {
		return err
	}
	// The directories as configured, every link met on the way included, then
	// the ones that really hold the file.
	if err := checkLinkedChain(pathDirectories(full, false), t, 0); err != nil {
		return err
	}
	final, err := finalPath(h)
	if err != nil {
		return err
	}
	var real []string
	for dir := filepath.Dir(final); ; dir = filepath.Dir(dir) {
		real = append(real, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	// Opened following links: the path is resolved already, and a volume
	// mounted in a folder must show its own root, not the mount point.
	for _, dir := range real {
		dh, err := openDirectory(dir, 0)
		if err != nil {
			return unsafeFile("a directory above it cannot be opened to read its security descriptor")
		}
		err = checkHandleDescriptor(dh, t, directoryReplaceRights, "a directory above it")
		windows.CloseHandle(dh)
		if err != nil {
			return err
		}
	}
	return nil
}

// pathDirectories lists the root and every component of full, outermost
// first; the last component only when withLast is set.
func pathDirectories(full string, withLast bool) []string {
	volume := filepath.VolumeName(full)
	dir := volume + `\`
	dirs := []string{dir}
	rest := strings.Trim(full[len(volume):], `\`)
	if rest == "" {
		return dirs
	}
	parts := strings.Split(rest, `\`)
	if !withLast {
		parts = parts[:len(parts)-1]
	}
	for _, part := range parts {
		dir = filepath.Join(dir, part)
		dirs = append(dirs, dir)
	}
	return dirs
}

func openDirectory(dir string, extra uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, shareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_ANONYMOUS|extra, 0)
}

const maxLinkHops = 8

// checkLinkedChain checks each directory as named, opening a link as the link
// object itself. A link must pass like a directory, and then the path it
// points to is walked the same way, component by component, so a link inside
// a link's target and the directory holding it are checked too.
func checkLinkedChain(dirs []string, t trustedSIDs, hops int) error {
	const what = "a directory in the configured path"
	for _, dir := range dirs {
		h, err := openDirectory(dir, windows.FILE_FLAG_OPEN_REPARSE_POINT)
		if err != nil {
			return unsafeFile("%s cannot be opened to read its security descriptor", what)
		}
		err = checkHandleDescriptor(h, t, directoryReplaceRights, what)
		var info windows.ByHandleFileInformation
		if err == nil {
			err = windows.GetFileInformationByHandle(h, &info)
		}
		var target string
		if err == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			target, err = linkTarget(h, dir)
		}
		windows.CloseHandle(h)
		if err != nil {
			return err
		}
		if target == "" {
			continue // an ordinary directory, or a mounted volume's root
		}
		if hops >= maxLinkHops {
			return unsafeFile("the configured path goes through more than %d links", maxLinkHops)
		}
		if err := checkLinkedChain(pathDirectories(target, true), t, hops+1); err != nil {
			return err
		}
	}
	return nil
}

const (
	fsctlGetReparsePoint = 0x000900A8
	reparseTagMountPoint = 0xA0000003
	reparseTagSymlink    = 0xA000000C
	symlinkFlagRelative  = 0x1
)

// linkTarget reads where a junction or directory symbolic link points, as a
// full Win32 path. A volume mount point (\??\Volume{...}) returns "": the
// mounted root is checked with the directories that really hold the file.
// Any other reparse point on a directory is refused.
func linkTarget(h windows.Handle, link string) (string, error) {
	buf := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var n uint32
	if err := windows.DeviceIoControl(h, fsctlGetReparsePoint, nil, 0, &buf[0], uint32(len(buf)), &n, nil); err != nil || n < 8 { // #nosec G115 -- buf is MAXIMUM_REPARSE_DATA_BUFFER_SIZE (16 KiB)
		return "", unsafeFile("a link in the configured path cannot be read")
	}
	tag := uint32(buf[0]) | uint32(buf[1])<<8 | uint32(buf[2])<<16 | uint32(buf[3])<<24
	u16 := func(at int) int { return int(buf[at]) | int(buf[at+1])<<8 }
	var pathStart int
	switch tag {
	case reparseTagMountPoint:
		pathStart = 16
	case reparseTagSymlink:
		pathStart = 20
	default:
		return "", unsafeFile("a directory in the configured path is a reparse point of an unsupported kind (tag 0x%x)", tag)
	}
	offset, length := u16(8), u16(10)
	if n < uint32(pathStart) || pathStart+offset+length > int(n) || length%2 != 0 {
		return "", unsafeFile("a link in the configured path cannot be read")
	}
	raw := buf[pathStart+offset : pathStart+offset+length]
	chars := make([]uint16, length/2)
	for i := range chars {
		chars[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	target := windows.UTF16ToString(chars)
	relative := tag == reparseTagSymlink && (uint32(buf[16])|uint32(buf[17])<<8)&symlinkFlagRelative != 0
	switch {
	case relative && filepath.VolumeName(target) != "":
		return "", unsafeFile("a link in the configured path points to a drive-relative path")
	case relative && strings.HasPrefix(target, `\`):
		// Rooted (\x): the system resolves it against the link's volume root.
		target = filepath.VolumeName(link) + target
	case relative:
		target = filepath.Join(filepath.Dir(link), target)
	case strings.HasPrefix(strings.ToLower(target), `\??\volume{`):
		// Only a whole mounted volume; a folder inside one would escape the walk.
		if end := strings.Index(target, "}"); end > 0 && strings.Trim(target[end+1:], `\`) == "" {
			return "", nil
		}
		return "", unsafeFile("a link in the configured path points into a volume by its GUID path")
	case strings.HasPrefix(strings.ToLower(target), `\??\unc\`):
		target = `\\` + target[len(`\??\UNC\`):]
	case strings.HasPrefix(target, `\??\`):
		target = target[len(`\??\`):]
	}
	full, err := fullPath(target)
	if err != nil || !ordinaryPath(full) || dotComponents(full) {
		return "", unsafeFile("a link in the configured path points outside ordinary file paths")
	}
	return full, nil
}

// dotComponents reports a \\?\ path with . or .. components, which
// GetFullPathName leaves alone but filepath would clean away.
func dotComponents(full string) bool {
	if !strings.HasPrefix(full, `\\?\`) {
		return false
	}
	for _, part := range strings.Split(full, `\`) {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

// checkHandleDescriptor reads the owner and DACL of an open object. The volume
// is checked first: on a volume without ACLs the object has no descriptor,
// and GetSecurityInfo would hand back nothing to read.
func checkHandleDescriptor(h windows.Handle, t trustedSIDs, rights windows.ACCESS_MASK, what string) error {
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return unsafeFile("the volume holding %s cannot be inspected", what)
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return unsafeFile("the volume holding %s keeps no access control lists", what)
	}
	// x/sys copies the descriptor before returning and would fault on a
	// missing one; the volume check above is the guard, this nil test a backstop.
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return unsafeFile("the security descriptor of %s cannot be read", what)
	}
	return checkDescriptor(sd, t, rights, what)
}

// finalPath is the path of the directory entry the handle was opened through,
// with every directory link resolved, as \\?\C:\... or \\?\UNC\server\share\...
func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalized|volumeNameDOS) // #nosec G115 -- buf is MAX_PATH, then at most 1<<15 elements (checked below)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		if n > 1<<15 {
			return "", errors.New("final path too long")
		}
		buf = make([]uint16, n)
	}
}

// checkDescriptor refuses an untrusted owner, a missing or NULL DACL, an
// allowed entry it cannot read, or an allowed entry that applies to the object
// and grants any of rights to an account that is not trusted.
func checkDescriptor(sd *windows.SECURITY_DESCRIPTOR, t trustedSIDs, rights windows.ACCESS_MASK, what string) error {
	// The owner, DACL and ACE pointers below point into sd's Go memory.
	defer runtime.KeepAlive(sd)
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return unsafeFile("%s has no owner", what)
	}
	if !contains(t.owners, owner) {
		return unsafeFile("%s is owned by %s, which is not a trusted account", what, owner.String())
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return unsafeFile("%s has no access control list, so every account has full access", what)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return unsafeFile("%s has an unreadable access control entry", what)
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue // applies only to objects created inside later
		}
		switch {
		case ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceType == accessAllowedCallbackACEType:
		case unsupportedAllowedACETypes[ace.Header.AceType]:
			return unsafeFile("%s has an access control entry of unsupported type %d", what, ace.Header.AceType)
		default:
			continue // deny, audit, alarm and label entries never grant access
		}
		if ace.Mask&rights == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !contains(t.holders, sid) {
			return unsafeFile("%s grants %s rights to change or replace it (access mask 0x%x)", what, sid.String(), uint32(ace.Mask))
		}
	}
	return nil
}
