package banking

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"money-module/internal/domain"
	"regexp"
	"strings"
)

var bsbPattern = regexp.MustCompile(`^[0-9]{3}-?[0-9]{3}$`)
var numberPattern = regexp.MustCompile(`^[0-9]{6,9}$`)

func Validate(in domain.BankInput) (domain.BankInput, error) {
	if !bsbPattern.MatchString(in.BSB) || !numberPattern.MatchString(in.AccountNumber) || strings.TrimSpace(in.Holder) == "" {
		return in, domain.Fail("InvalidArgument", "invalid banking details")
	}
	in.BSB = strings.ReplaceAll(in.BSB, "-", "")
	in.Holder = strings.TrimSpace(in.Holder)
	return in, nil
}

type Crypto struct {
	aead  cipher.AEAD
	KeyID string
}

func NewCrypto(encoded string) (*Crypto, error) {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("MM_BANK_ENCRYPTION_KEY must encode 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(key)
	return &Crypto{aead, hex.EncodeToString(sum[:16])}, nil
}
func aad(id domain.ID) []byte { return append([]byte("mm-bank:v1:"), id[:]...) }
func (c *Crypto) Seal(id domain.ID, value domain.BankInput) (nonce, ciphertext []byte, err error) {
	plain, err := json.Marshal(value)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, c.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, c.aead.Seal(nil, nonce, plain, aad(id)), nil
}
func (c *Crypto) Open(id domain.ID, keyID string, nonce, ciphertext []byte) (domain.BankInput, error) {
	var value domain.BankInput
	if keyID != c.KeyID || len(nonce) != c.aead.NonceSize() {
		return value, fmt.Errorf("bank encryption metadata mismatch")
	}
	plain, err := c.aead.Open(nil, nonce, ciphertext, aad(id))
	if err != nil {
		return value, fmt.Errorf("bank authentication failed")
	}
	if json.Unmarshal(plain, &value) != nil {
		return value, fmt.Errorf("invalid encrypted payload")
	}
	return value, nil
}

// View builds the masked response. BSBs are stored as six digits and returned in
// the conventional "062-000" form.
func View(id domain.ID, in domain.BankInput) domain.BankView {
	return domain.BankView{AccountID: id, BSB: formatBSB(in.BSB), MaskedAccountNumber: "****" + in.AccountNumber[len(in.AccountNumber)-4:], Holder: in.Holder}
}

func formatBSB(digits string) string {
	if len(digits) != 6 {
		return digits
	}
	return digits[:3] + "-" + digits[3:]
}
