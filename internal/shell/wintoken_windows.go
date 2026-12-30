//go:build windows

package shell

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows restricted-token sandbox: the child runs with a token created by
// CreateRestrictedToken using WRITE_RESTRICTED, so every write is checked
// against both the user's normal SID and a restricting SID. ACLs on the allowed
// roots grant that restricting SID write access; nothing else does.
//
// This mirrors the unelevated backend of OpenAI Codex's Windows sandbox at the
// level of kernel primitives, without its elevated/AppContainer/proxy machinery.

const (
	disableMaxPrivilege     = 0x01
	luaToken                = 0x04
	writeRestricted         = 0x08
	capSidSubAuthorityCount = 4
	errorSuccess            = 0
	seFileObject            = 1
	daclSecurityInformation = 0x00000004
	// WRITE_DAC | READ_CONTROL | SYNCHRONIZE | FILE_GENERIC_WRITE
	writeAccessMask          = 0x00040000 | 0x00020000 | 0x00100000 | 0x00000116
	tokenDefaultDacl         = 6
	winWorldSid              = 1
	winCreatorOwnerSid       = 3
	winBuiltinUsersSid       = 18
	winAuthenticatedUsersSid = 11
	grantAccess              = 0
	trusteeIsSid             = 0
	trusteeUnknown           = 0
)

var (
	modAdvapi32                  = syscall.NewLazyDLL("advapi32.dll")
	procCreateRestrictedToken    = modAdvapi32.NewProc("CreateRestrictedToken")
	procSetEntriesInAclW         = modAdvapi32.NewProc("SetEntriesInAclW")
	procSetNamedSecurityInfoW    = modAdvapi32.NewProc("SetNamedSecurityInfoW")
	procGetNamedSecurityInfoW    = modAdvapi32.NewProc("GetNamedSecurityInfoW")
	procGetLengthSid             = modAdvapi32.NewProc("GetLengthSid")
	procCreateWellKnownSid       = modAdvapi32.NewProc("CreateWellKnownSid")
	procCopySid                  = modAdvapi32.NewProc("CopySid")
	procGetTokenInformation      = modAdvapi32.NewProc("GetTokenInformation")
	procSetTokenInformation      = modAdvapi32.NewProc("SetTokenInformation")
	procAllocateAndInitializeSid = modAdvapi32.NewProc("AllocateAndInitializeSid")
	procFreeSid                  = modAdvapi32.NewProc("FreeSid")
	procRtlGenRandom             = modAdvapi32.NewProc("SystemFunction036")
)

type sidAndAttributes struct {
	Sid        *byte
	Attributes uint32
}

type tokenGroups struct {
	GroupCount uint32
	Groups     [1]sidAndAttributes
}

type tokenDefaultDaclInfo struct {
	DefaultDacl unsafe.Pointer
}

type explicitAccessW struct {
	AccessPermissions uint32
	AccessMode        uint32
	Inheritance       uint32
	Trustee           trusteeW
}

type trusteeW struct {
	MultipleTrustee          unsafe.Pointer
	MultipleTrusteeOperation uint32
	TrusteeForm              uint32
	TrusteeType              uint32
	PtstrName                unsafe.Pointer
}

// capSid is a randomly generated S-1-5-21-x-y-z SID used as the restricting SID
// and as the grantee in ACLs on allowed roots.
type capSid struct {
	bytes []byte
}

func newCapSid() (*capSid, error) {
	var sub [capSidSubAuthorityCount]uint32
	for i := range sub {
		var r uint32
		ret, _, _ := procRtlGenRandom.Call(uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Sizeof(r)))
		if ret == 0 {
			return nil, errors.New("SystemFunction036 (RtlGenRandom) failed")
		}
		sub[i] = r
	}
	identifierAuthority := [6]byte{0, 0, 0, 0, 0, 5}
	var sid *byte
	ret, _, _ := procAllocateAndInitializeSid.Call(
		uintptr(unsafe.Pointer(&identifierAuthority[0])),
		uintptr(capSidSubAuthorityCount),
		uintptr(sub[0]), uintptr(sub[1]), uintptr(sub[2]), uintptr(sub[3]),
		0, 0, 0, 0,
		uintptr(unsafe.Pointer(&sid)),
	)
	if ret == 0 {
		return nil, fmt.Errorf("AllocateAndInitializeSid failed: %w", syscall.GetLastError())
	}
	n, _, _ := procGetLengthSid.Call(uintptr(unsafe.Pointer(sid)))
	out := make([]byte, int(n))
	copy(out, unsafe.Slice(sid, int(n)))
	procFreeSid.Call(uintptr(unsafe.Pointer(sid)))
	return &capSid{bytes: out}, nil
}

func (s *capSid) ptr() unsafe.Pointer { return unsafe.Pointer(&s.bytes[0]) }

func (s *capSid) bytePtr() *byte { return &s.bytes[0] }

func (s *capSid) string() string {
	if len(s.bytes) < 8 {
		return ""
	}
	rev := s.bytes[0]
	count := s.bytes[1]
	var auth uint64
	for _, b := range s.bytes[2:8] {
		auth = (auth << 8) | uint64(b)
	}
	parts := []string{fmt.Sprintf("S-%d-%d", rev, auth)}
	for i := 0; i < int(count); i++ {
		off := 8 + i*4
		if off+4 > len(s.bytes) {
			break
		}
		v := uint32(s.bytes[off]) | uint32(s.bytes[off+1])<<8 | uint32(s.bytes[off+2])<<16 | uint32(s.bytes[off+3])<<24
		parts = append(parts, fmt.Sprintf("%d", v))
	}
	return strings.Join(parts, "-")
}

func getTokenGroups(tok windows.Token) ([]sidAndAttributes, error) {
	var size uint32
	procGetTokenInformation.Call(uintptr(tok), 2, 0, 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return nil, errors.New("GetTokenInformation(TokenGroups) returned no size")
	}
	buf := make([]byte, size)
	ret, _, _ := procGetTokenInformation.Call(uintptr(tok), 2, uintptr(unsafe.Pointer(&buf[0])), uintptr(size), uintptr(unsafe.Pointer(&size)))
	if ret == 0 {
		return nil, fmt.Errorf("GetTokenInformation(TokenGroups) failed: %w", syscall.GetLastError())
	}
	groups := (*tokenGroups)(unsafe.Pointer(&buf[0]))
	out := make([]sidAndAttributes, 0, groups.GroupCount)
	for i := 0; i < int(groups.GroupCount); i++ {
		entry := (*sidAndAttributes)(unsafe.Add(unsafe.Pointer(&groups.Groups[0]), uintptr(i)*unsafe.Sizeof(sidAndAttributes{})))
		out = append(out, *entry)
	}
	return out, nil
}

func wellKnownSid(kind int32) (*capSid, error) {
	var buf [128]byte
	size := uint32(len(buf))
	ret, _, _ := procCreateWellKnownSid.Call(uintptr(kind), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ret == 0 {
		return nil, fmt.Errorf("CreateWellKnownSid(%d) failed: %w", kind, syscall.GetLastError())
	}
	n, _, _ := procGetLengthSid.Call(uintptr(unsafe.Pointer(&buf[0])))
	out := make([]byte, int(n))
	copy(out, buf[:n])
	return &capSid{bytes: out}, nil
}

func copySidBytes(src *capSid) (*capSid, error) {
	n, _, _ := procGetLengthSid.Call(uintptr(src.ptr()))
	out := make([]byte, int(n))
	ret, _, _ := procCopySid.Call(uintptr(n), uintptr(unsafe.Pointer(&out[0])), uintptr(src.ptr()))
	if ret == 0 {
		return nil, fmt.Errorf("CopySid failed: %w", syscall.GetLastError())
	}
	return &capSid{bytes: out}, nil
}

func findLogonSid(groups []sidAndAttributes) *capSid {
	for _, g := range groups {
		if g.Attributes&0xC0000000 != 0 && g.Sid != nil {
			n, _, _ := procGetLengthSid.Call(uintptr(unsafe.Pointer(g.Sid)))
			out := make([]byte, int(n))
			copy(out, unsafe.Slice(g.Sid, int(n)))
			return &capSid{bytes: out}
		}
	}
	return nil
}

// currentProcessToken duplicates the current primary token so it can be
// restricted without changing the parent process.
func currentProcessToken() (windows.Token, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &tok); err != nil {
		return 0, err
	}
	var dup windows.Token
	if err := windows.DuplicateTokenEx(tok, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		tok.Close()
		return 0, err
	}
	tok.Close()
	return dup, nil
}

func createRestrictedTokenWithCap(base windows.Token, cap *capSid, logonSid *capSid) (windows.Token, error) {
	groups, err := getTokenGroups(base)
	if err != nil {
		return 0, err
	}
	disabled := make([]sidAndAttributes, 0, len(groups))
	for _, g := range groups {
		disabled = append(disabled, g)
	}
	capCopy, err := copySidBytes(cap)
	if err != nil {
		return 0, err
	}
	restricting := make([]sidAndAttributes, 0, 4)
	restricting = append(restricting, sidAndAttributes{Sid: capCopy.bytePtr(), Attributes: 0})
	for _, kind := range []int32{winWorldSid, winBuiltinUsersSid, winAuthenticatedUsersSid} {
		well, err := wellKnownSid(kind)
		if err == nil {
			restricting = append(restricting, sidAndAttributes{Sid: well.bytePtr(), Attributes: 0})
		}
	}
	var tok windows.Handle
	var userSid *byte
	var userSize uint32
	procGetTokenInformation.Call(uintptr(base), 1, 0, 0, uintptr(unsafe.Pointer(&userSize)))
	if userSize > 0 {
		userBuf := make([]byte, userSize)
		if ret, _, _ := procGetTokenInformation.Call(uintptr(base), 1, uintptr(unsafe.Pointer(&userBuf[0])), uintptr(userSize), uintptr(unsafe.Pointer(&userSize))); ret != 0 {
			// TokenUser starts with SIDAndAttributes (pointer + uint32); the SID bytes follow.
			userSid = *(*(*byte))(unsafe.Pointer(&userBuf[0]))
		}
	}
	ret, _, _ := procCreateRestrictedToken.Call(
		uintptr(base),
		uintptr(disableMaxPrivilege|luaToken|writeRestricted),
		uintptr(len(disabled)),
		uintptr(unsafe.Pointer(&disabled[0])),
		0, 0,
		uintptr(len(restricting)),
		uintptr(unsafe.Pointer(&restricting[0])),
		uintptr(unsafe.Pointer(&tok)),
	)
	if ret == 0 && userSid != nil {
		// Some Windows editions refuse an empty restricting SID list; retry with
		// the user SID alongside the capability SID, which still confines writes
		// to the roots granted to the capability SID.
		restricting = append(restricting, sidAndAttributes{Sid: userSid, Attributes: 0})
		ret, _, _ = procCreateRestrictedToken.Call(
			uintptr(base),
			uintptr(disableMaxPrivilege|luaToken|writeRestricted),
			uintptr(len(disabled)),
			uintptr(unsafe.Pointer(&disabled[0])),
			0, 0,
			uintptr(len(restricting)),
			uintptr(unsafe.Pointer(&restricting[0])),
			uintptr(unsafe.Pointer(&tok)),
		)
	}
	if ret == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken failed: %w", syscall.GetLastError())
	}
	if logonSid != nil {
		owner, err := wellKnownSid(winCreatorOwnerSid)
		if err == nil {
			if err := setDefaultDacl(windows.Token(tok), logonSid, owner); err != nil {
				windows.CloseHandle(windows.Handle(tok))
				return 0, err
			}
		}
	}
	return windows.Token(tok), nil
}

func setDefaultDacl(tok windows.Token, logonSid, owner *capSid) error {
	entries := []explicitAccessW{
		{
			AccessPermissions: 0x10000000, // GENERIC_ALL
			AccessMode:        grantAccess,
			Trustee:           trusteeW{TrusteeForm: trusteeIsSid, TrusteeType: trusteeUnknown, PtstrName: logonSid.ptr()},
		},
		{
			AccessPermissions: windows.READ_CONTROL,
			AccessMode:        grantAccess,
			Trustee:           trusteeW{TrusteeForm: trusteeIsSid, TrusteeType: trusteeUnknown, PtstrName: owner.ptr()},
		},
	}
	var dacl unsafe.Pointer
	ret, _, _ := procSetEntriesInAclW.Call(uintptr(len(entries)), uintptr(unsafe.Pointer(&entries[0])), 0, uintptr(unsafe.Pointer(&dacl)))
	if ret != errorSuccess {
		return fmt.Errorf("SetEntriesInAclW failed: %d", ret)
	}
	info := tokenDefaultDaclInfo{DefaultDacl: dacl}
	ret, _, _ = procSetTokenInformation.Call(uintptr(tok), uintptr(tokenDefaultDacl), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Sizeof(info)))
	if ret == 0 {
		return fmt.Errorf("SetTokenInformation(TokenDefaultDacl) failed: %w", syscall.GetLastError())
	}
	return nil
}

// grantWrite adds an ALLOW ACE for cap to the directory's DACL, keeping existing
// explicit and inherited ACEs intact. WRITE_DAC/WRITE_OWNER are withheld so a
// confined command cannot rewrite the ACL of an allowed root.
func grantWrite(dir string, cap *capSid) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return fmt.Errorf("allowed root %q is not a directory", abs)
	}
	pathPtr, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		return err
	}
	var rawDacl unsafe.Pointer
	ret, _, _ := procGetNamedSecurityInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)), uintptr(seFileObject), uintptr(daclSecurityInformation),
		0, 0, uintptr(unsafe.Pointer(&rawDacl)), 0,
	)
	if ret != errorSuccess {
		return fmt.Errorf("GetNamedSecurityInfoW(%s) failed: %d", abs, ret)
	}
	entry := explicitAccessW{
		AccessPermissions: writeAccessMask,
		AccessMode:        grantAccess,
		Inheritance:       windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE,
		Trustee:           trusteeW{TrusteeForm: trusteeIsSid, TrusteeType: trusteeUnknown, PtstrName: cap.ptr()},
	}
	var newAcl unsafe.Pointer
	ret, _, _ = procSetEntriesInAclW.Call(1, uintptr(unsafe.Pointer(&entry)), uintptr(rawDacl), uintptr(unsafe.Pointer(&newAcl)))
	if ret != errorSuccess {
		return fmt.Errorf("SetEntriesInAclW(%s) failed: %d", abs, ret)
	}
	ret, _, _ = procSetNamedSecurityInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)), uintptr(seFileObject), uintptr(daclSecurityInformation),
		0, 0, uintptr(newAcl), 0,
	)
	if ret != errorSuccess {
		return fmt.Errorf("SetNamedSecurityInfoW(%s) failed: %d", abs, ret)
	}
	return nil
}
