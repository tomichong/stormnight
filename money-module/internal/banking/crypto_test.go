package banking

import (
	"bytes"
	"encoding/base64"
	"github.com/google/uuid"
	"money-module/internal/domain"
	"testing"
)

func TestAuthenticatedBankPayload(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	c, err := NewCrypto(key)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	in, err := Validate(domain.BankInput{BSB: "062-000", AccountNumber: "00123456", Holder: "  Example Holder  "})
	if err != nil {
		t.Fatal(err)
	}
	n, data, err := c.Seal(id, in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Open(id, c.KeyID, n, data)
	if err != nil || out != in {
		t.Fatal("round trip failed", err)
	}
	n2, _, _ := c.Seal(id, in)
	if bytes.Equal(n, n2) {
		t.Fatal("nonce reused")
	}
	if bytes.Contains(data, []byte(in.AccountNumber)) || bytes.Contains(data, []byte(in.BSB)) {
		t.Fatal("plaintext in encrypted payload")
	}
	if _, err = c.Open(uuid.New(), c.KeyID, n, data); err == nil {
		t.Fatal("cross-account ciphertext accepted")
	}
	data[0] ^= 1
	if _, err = c.Open(id, c.KeyID, n, data); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	if _, err = c.Open(id, c.KeyID, n[:1], data); err == nil {
		t.Fatal("short nonce accepted")
	}
	v := View(id, out)
	if v.MaskedAccountNumber != "****3456" || v.BSB != "062-000" || v.Holder != "Example Holder" {
		t.Fatal("incorrect bank response")
	}
}
func TestBankValidation(t *testing.T) {
	for _, in := range []domain.BankInput{
		{BSB: "12345", AccountNumber: "123456", Holder: "name"},
		{BSB: "123-456", AccountNumber: "12345", Holder: "name"},
		{BSB: "123456", AccountNumber: "1234567890", Holder: "name"},
		{BSB: "１２３４５６", AccountNumber: "123456", Holder: "name"},
		{BSB: "123456", AccountNumber: "123456", Holder: " \t"},
	} {
		if _, err := Validate(in); err == nil {
			t.Error("invalid input accepted")
		}
	}
	for _, n := range []string{"123456", "000000000"} {
		if _, err := Validate(domain.BankInput{BSB: "123-456", AccountNumber: n, Holder: "name"}); err != nil {
			t.Error(err)
		}
	}
	for _, key := range []string{"", "bad", base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		if _, err := NewCrypto(key); err == nil {
			t.Error("bad key accepted")
		}
	}
}
