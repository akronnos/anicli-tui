package smb

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rc4"
	"strings"
	"unicode/utf16"

	"golang.org/x/crypto/md4"
)

// Signing in: NTLMv2 messages, wrapped in SPNEGO.

const (
	ntlmNegotiate    = 1
	ntlmChallenge    = 2
	ntlmAuthenticate = 3
)

const ntlmMagic = "NTLMSSP\x00"

// ntlmMessage finds the NTLM message in a client's token. wrapped tells
// whether it came in SPNEGO, as the answer must then.
func ntlmMessage(token []byte) (kind uint32, msg []byte, wrapped bool) {
	i := bytes.Index(token, []byte(ntlmMagic))
	if i < 0 || len(token)-i < 16 {
		return 0, nil, i != 0
	}
	msg = token[i:]
	return le.Uint32(msg[8:]), msg, i > 0
}

// account is the one user there is.
type account struct {
	user string
	hash []byte // of the password
}

func newAccount(user, password string) account {
	h := md4.New()
	h.Write(toUTF16(password))
	return account{user: user, hash: h.Sum(nil)}
}

func hmacMD5(key []byte, parts ...[]byte) []byte {
	m := hmac.New(md5.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// check verifies the answer to challenge and returns the session's key.
func (a account) check(msg []byte, challenge [8]byte) (key []byte, good bool) {
	if len(msg) < 64 {
		return nil, false
	}
	field := func(at int) []byte {
		n, off := int(le.Uint16(msg[at:])), int(le.Uint32(msg[at+4:]))
		if n == 0 || off < 0 || off > len(msg) || n > len(msg)-off {
			return nil
		}
		return msg[off : off+n]
	}
	answer, domain, user, sealed := field(20), field(28), fromUTF16(field(36)), field(52)
	if len(answer) < 16+28 || !strings.EqualFold(user, a.user) { // shorter: NTLMv1 or nobody
		return nil, false
	}
	owner := hmacMD5(a.hash, toUTF16(strings.ToUpper(user)), domain)
	proof := hmacMD5(owner, challenge[:], answer[16:])
	if !hmac.Equal(proof, answer[:16]) {
		return nil, false
	}
	key = hmacMD5(owner, proof)
	if le.Uint32(msg[60:])&ntlmKeyExchange != 0 {
		if len(sealed) != 16 {
			return nil, false
		}
		c, err := rc4.NewCipher(key)
		if err != nil {
			return nil, false
		}
		key = make([]byte, 16)
		c.XORKeyStream(key, sealed)
	}
	return key, true
}

const (
	ntlmUnicode     = 0x00000001
	ntlmKeyExchange = 0x40000000
	// What the server can do, of what a client may ask.
	ntlmOffered = ntlmUnicode | ntlmKeyExchange | 0x4 /* target */ | 0x10 /* sign */ | 0x20 /* seal */ |
		0x200 /* NTLM */ | 0x8000 /* always sign */ | 0x80000 /* extended session security */ |
		0x20000000 /* 128 */ | 0x80000000 /* 56 */
	ntlmAlways = ntlmUnicode | 0x200 | 0x20000 /* target is a server */ | 0x80000 | 0x800000 /* target info */
)

const computerName = "ANICLI"

// challengeToken answers a client's first message.
func challengeToken(asked []byte, challenge [8]byte, wrapped bool) []byte {
	name := toUTF16(computerName)
	var info []byte
	for _, id := range []uint16{2, 1, 4, 3} { // domain and computer, NetBIOS and DNS
		info = le.AppendUint16(info, id)
		info = le.AppendUint16(info, uint16(len(name)))
		info = append(info, name...)
	}
	info = append(info, 0, 0, 0, 0)

	b := make([]byte, 56, 56+len(name)+len(info))
	copy(b, ntlmMagic)
	le.PutUint32(b[8:], ntlmChallenge)
	field := func(at, n, off int) {
		le.PutUint16(b[at:], uint16(n))
		le.PutUint16(b[at+2:], uint16(n))
		le.PutUint32(b[at+4:], uint32(off))
	}
	field(12, len(name), 56)
	le.PutUint32(b[20:], le.Uint32(asked[12:])&ntlmOffered|ntlmAlways)
	copy(b[24:], challenge[:])
	field(40, len(info), 56+len(name))
	b = append(append(b, name...), info...)
	if !wrapped {
		return b
	}
	return der(0xa1, der(0x30, der(0xa0, der(0x0a, []byte{1})), der(0xa1, oidNTLM), der(0xa2, der(0x04, b))))
}

// doneToken tells the client it is in.
func doneToken(wrapped bool) []byte {
	if !wrapped {
		return nil
	}
	return der(0xa1, der(0x30, der(0xa0, der(0x0a, []byte{0}))))
}

// serverMechs says that NTLM is the way to sign in.
func serverMechs() []byte {
	return der(0x60, oidSPNEGO, der(0xa0, der(0x30, der(0xa0, der(0x30, oidNTLM)))))
}

var (
	oidSPNEGO = []byte{0x06, 6, 0x2b, 6, 1, 5, 5, 2}
	oidNTLM   = []byte{0x06, 10, 0x2b, 6, 1, 4, 1, 0x82, 0x37, 2, 2, 10}
)

func der(tag byte, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	n := len(body)
	var out []byte
	switch {
	case n < 0x80:
		out = []byte{tag, byte(n)}
	case n < 0x100:
		out = []byte{tag, 0x81, byte(n)}
	default:
		out = []byte{tag, 0x82, byte(n >> 8), byte(n)}
	}
	return append(out, body...)
}

func toUTF16(s string) []byte {
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = le.AppendUint16(out, u)
	}
	return out
}

func fromUTF16(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = le.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}
