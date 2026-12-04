package drivers

import (
	"crypto/rand"
	"crypto/sha512"
	"fmt"
	"math/big"
	"strings"
)

// The one-time password of a MOK enrollment, and the hash mokutil keeps.
//
// mokutil asks for a password when it queues a key, keeps only its hash
// (the firmware variable MokAuth), and MokManager asks for the password at
// the next start: that the person types it at the console proves they are
// at the computer. From the desktop the assistant makes the password
// itself: digits only, because MokManager reads the keyboard with the US
// layout, and a password nobody chose cannot be someone's real password,
// so its hash, which the proposal carries to the executor, gives nothing
// away. The password is printed once, to the person who asked, and never
// written anywhere.

// OTPDigits is the length of a generated one-time password.
const OTPDigits = 8

// NewOTP returns a random one-time password of OTPDigits digits.
func NewOTP() (string, error) {
	var b strings.Builder
	for i := 0; i < OTPDigits; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			return "", err
		}
		b.WriteByte(byte('0' + n.Int64()))
	}
	return b.String(), nil
}

const cryptAlphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// NewSalt returns a random 16 character crypt salt.
func NewSalt() (string, error) {
	var b strings.Builder
	for i := 0; i < 16; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(cryptAlphabet))))
		if err != nil {
			return "", err
		}
		b.WriteByte(cryptAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// SHA512Crypt is crypt(3)'s SHA-512 method ("$6$", Ulrich Drepper's
// specification) with the default 5000 rounds, which is what
// mokutil --generate-hash writes and --hash-file reads. The salt is cut
// to 16 characters like crypt(3) does.
func SHA512Crypt(password, salt string) string {
	if len(salt) > 16 {
		salt = salt[:16]
	}
	p, s := []byte(password), []byte(salt)
	const rounds = 5000

	alt := sha512.New()
	alt.Write(p)
	alt.Write(s)
	alt.Write(p)
	altSum := alt.Sum(nil)

	a := sha512.New()
	a.Write(p)
	a.Write(s)
	cnt := len(p)
	for ; cnt > 64; cnt -= 64 {
		a.Write(altSum)
	}
	a.Write(altSum[:cnt])
	for cnt = len(p); cnt > 0; cnt >>= 1 {
		if cnt&1 != 0 {
			a.Write(altSum)
		} else {
			a.Write(p)
		}
	}
	c := a.Sum(nil)

	dp := sha512.New()
	for i := 0; i < len(p); i++ {
		dp.Write(p)
	}
	dpSum := dp.Sum(nil)
	pSeq := make([]byte, 0, len(p))
	for len(pSeq)+64 <= len(p) {
		pSeq = append(pSeq, dpSum...)
	}
	pSeq = append(pSeq, dpSum[:len(p)-len(pSeq)]...)

	ds := sha512.New()
	for i := 0; i < 16+int(c[0]); i++ {
		ds.Write(s)
	}
	sSeq := ds.Sum(nil)[:len(s)]

	for i := 0; i < rounds; i++ {
		h := sha512.New()
		if i&1 != 0 {
			h.Write(pSeq)
		} else {
			h.Write(c)
		}
		if i%3 != 0 {
			h.Write(sSeq)
		}
		if i%7 != 0 {
			h.Write(pSeq)
		}
		if i&1 != 0 {
			h.Write(c)
		} else {
			h.Write(pSeq)
		}
		c = h.Sum(nil)
	}

	var out strings.Builder
	enc := func(b2, b1, b0 byte, n int) {
		w := uint(b2)<<16 | uint(b1)<<8 | uint(b0)
		for ; n > 0; n-- {
			out.WriteByte(cryptAlphabet[w&0x3f])
			w >>= 6
		}
	}
	order := [][3]int{{0, 21, 42}, {22, 43, 1}, {44, 2, 23}, {3, 24, 45}, {25, 46, 4}, {47, 5, 26}, {6, 27, 48}, {28, 49, 7},
		{50, 8, 29}, {9, 30, 51}, {31, 52, 10}, {53, 11, 32}, {12, 33, 54}, {34, 55, 13}, {56, 14, 35}, {15, 36, 57},
		{37, 58, 16}, {59, 17, 38}, {18, 39, 60}, {40, 61, 19}, {62, 20, 41}}
	for _, o := range order {
		enc(c[o[0]], c[o[1]], c[o[2]], 4)
	}
	enc(0, 0, c[63], 2)
	return fmt.Sprintf("$6$%s$%s", salt, out.String())
}
