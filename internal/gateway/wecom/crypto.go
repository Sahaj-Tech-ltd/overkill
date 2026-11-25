package wecom

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// WeCom callback encryption (企业微信 加解密方案):
//
//	msg_signature = hex(sha1(sort(token, timestamp, nonce, msg_encrypt) joined))
//	AESKey        = base64(EncodingAESKey + "=")   // 32 bytes, AES-256
//	IV            = AESKey[:16]
//	msg_encrypt   = base64(AES-256-CBC(random(16) + len(msg) as uint32 BE + msg + receiveid))
//
// with PKCS#7 padding to a multiple of 32 bytes. For self-built app
// callbacks receiveid is the corp ID.

const pkcs7Block = 32

// cryptor holds the derived key for one app.
type cryptor struct {
	token  string
	key    []byte
	corpID string
}

func newCryptor(token, encodingAESKey, corpID string) (*cryptor, error) {
	if len(encodingAESKey) != 43 {
		return nil, errors.New("wecom: encoding_aes_key must be 43 characters")
	}
	key, err := base64.StdEncoding.DecodeString(encodingAESKey + "=")
	if err != nil || len(key) != 32 {
		return nil, errors.New("wecom: encoding_aes_key is not valid base64 for a 32-byte key")
	}
	if token == "" || corpID == "" {
		return nil, errors.New("wecom: token and corp_id are required")
	}
	return &cryptor{token: token, key: key, corpID: corpID}, nil
}

// signature computes msg_signature for the given values.
func (c *cryptor) signature(timestamp, nonce, encrypted string) string {
	parts := []string{c.token, timestamp, nonce, encrypted}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(sum[:])
}

// verify reports whether sig matches (constant time).
func (c *cryptor) verify(sig, timestamp, nonce, encrypted string) bool {
	if sig == "" || timestamp == "" || nonce == "" || encrypted == "" {
		return false
	}
	want := c.signature(timestamp, nonce, encrypted)
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(want)) == 1
}

// decrypt opens msg_encrypt and checks the receive ID.
func (c *cryptor) decrypt(encrypted string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, fmt.Errorf("wecom: encrypt field is not base64: %w", err)
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return nil, errors.New("wecom: ciphertext length is not a multiple of the AES block size")
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, c.key[:aes.BlockSize]).CryptBlocks(plain, raw)
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > pkcs7Block || pad > len(plain) {
		return nil, errors.New("wecom: bad padding")
	}
	for _, b := range plain[len(plain)-pad:] {
		if int(b) != pad {
			return nil, errors.New("wecom: bad padding")
		}
	}
	plain = plain[:len(plain)-pad]
	if len(plain) < 20 {
		return nil, errors.New("wecom: decrypted message too short")
	}
	n := binary.BigEndian.Uint32(plain[16:20])
	if uint64(n) > uint64(len(plain)-20) {
		return nil, errors.New("wecom: bad message length")
	}
	msg := plain[20 : 20+n]
	if rid := string(plain[20+n:]); rid != c.corpID {
		return nil, fmt.Errorf("wecom: receive id %q does not match corp_id", rid)
	}
	return msg, nil
}

// encrypt seals msg (used by tests and for passive replies).
func (c *cryptor) encrypt(msg []byte) (string, error) {
	var buf bytes.Buffer
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	buf.Write(rnd[:])
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(msg)))
	buf.Write(l[:])
	buf.Write(msg)
	buf.WriteString(c.corpID)
	pad := pkcs7Block - buf.Len()%pkcs7Block
	buf.Write(bytes.Repeat([]byte{byte(pad)}, pad))
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	out := make([]byte, buf.Len())
	cipher.NewCBCEncrypter(block, c.key[:aes.BlockSize]).CryptBlocks(out, buf.Bytes())
	return base64.StdEncoding.EncodeToString(out), nil
}
