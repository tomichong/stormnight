package domain

import (
	"errors"
	"github.com/google/uuid"
)

type ID = uuid.UUID
type Kind string

const (
	Real    Kind = "REAL"
	Virtual Kind = "VIRTUAL"
)

type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string        { return e.Message }
func Fail(code, message string) error { return &Error{code, message} }
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "Internal"
}
func ParseID(b []byte) (ID, error) {
	if len(b) != 16 {
		return ID{}, Fail("InvalidArgument", "UUID must contain exactly 16 bytes")
	}
	var id ID
	copy(id[:], b)
	return id, nil
}

type Society struct {
	ID                          ID
	Name                        string
	Number                      uint64
	RealLedger, VirtualLedger   uint32
	Root, RealPool, VirtualPool ID
	State                       string
	Archived                    bool
}
type Wallet struct {
	ID, SocietyID, OwnerID ID
	Name, OwnerType        string
	Kind                   Kind
	State                  string
	Archived               bool
}
type LogicalTransfer struct {
	ID, Sender, Receiver ID
	Timestamp            uint64
}
type PaymentKind uint16

const (
	RootIn PaymentKind = iota + 1
	RootOut
	BudgetSend
	AccountToBudget
	BudgetToAccount
)

type BankInput struct{ BSB, AccountNumber, Holder string }
type BankView struct {
	AccountID                        ID
	BSB, MaskedAccountNumber, Holder string
}
