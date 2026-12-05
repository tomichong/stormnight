// These tests run against an isolated Compose project, not mocks. See vm/test-integration.sh.
package integration

import (
	"bytes"
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	pb "warchest/protos/mm_pb"
)

func setup(t *testing.T) (context.Context, pb.MoneyModuleClient, *pgxpool.Pool) {
	t.Helper()
	if os.Getenv("MM_INTEGRATION") != "1" {
		t.Skip("set MM_INTEGRATION=1 against isolated Compose stack")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	t.Cleanup(cancel)
	conn, err := grpc.NewClient("money_module:6767", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	p, err := pgxpool.New(ctx, os.Getenv("MM_ADMIN_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return ctx, pb.NewMoneyModuleClient(conn), p
}
func uid() *pb.UUID { u := uuid.New(); return &pb.UUID{Value: u[:]} }
func code(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("code=%s want=%s err=%v", status.Code(err), want, err)
	}
}
func society(t *testing.T, ctx context.Context, c pb.MoneyModuleClient) *pb.Society {
	t.Helper()
	s, err := c.CreateSociety(ctx, &pb.CreateSocietyRequest{Name: "integration"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func account(t *testing.T, ctx context.Context, c pb.MoneyModuleClient, s *pb.Society) *pb.WalletDetailsResponse {
	t.Helper()
	w, err := c.CreateAccount(ctx, &pb.CreateAccountRequest{SocietyId: s.Id, OwnerId: uid(), OwnerType: pb.OwnerType_ORG, BudgetName: "account"})
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func budget(t *testing.T, ctx context.Context, c pb.MoneyModuleClient, s *pb.Society) *pb.WalletDetailsResponse {
	t.Helper()
	w, err := c.CreateBudget(ctx, &pb.CreateBudgetRequest{SocietyId: s.Id, OwnerId: uid(), BudgetName: "budget"})
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func contains(t *testing.T, r *pb.TransfersResponse, id, sender, receiver *pb.UUID) {
	t.Helper()
	for _, x := range r.Transfers {
		if bytes.Equal(x.TransferId.Value, id.Value) {
			if !bytes.Equal(x.Sender.Value, sender.Value) || !bytes.Equal(x.Receiver.Value, receiver.Value) {
				t.Fatal("logical endpoints differ")
			}
			return
		}
	}
	t.Fatal("missing logical transaction ID")
}
func TestContract(t *testing.T) {
	ctx, c, p := setup(t)
	s := society(t, ctx, c)
	s2 := society(t, ctx, c)
	a := account(t, ctx, c, s)
	b := budget(t, ctx, c, s)
	b2 := budget(t, ctx, c, s)
	foreign := budget(t, ctx, c, s2)
	w, err := c.ReadAccount(ctx, &pb.GetWalletDetailsRequest{Id: a.Id})
	if err != nil {
		t.Fatal(err)
	}
	if w.OwnerType != pb.OwnerType_ORG || w.WalletType != pb.WalletType_ACCOUNT || !bytes.Equal(w.SocietyId.Value, s.Id.Value) || !bytes.Equal(w.OwnerId.Value, a.OwnerId.Value) {
		t.Fatal("incorrect wallet metadata")
	}
	a2, err := c.CreateAccount(ctx, &pb.CreateAccountRequest{SocietyId: s.Id, OwnerId: a.OwnerId, BudgetName: "second"})
	if err != nil || bytes.Equal(a.Id.Value, a2.Id.Value) {
		t.Fatal("multiple wallets per owner failed", err)
	}
	_, err = c.ReadBudget(ctx, &pb.GetWalletDetailsRequest{Id: a.Id})
	code(t, err, codes.InvalidArgument)
	for _, bad := range []*pb.UUID{nil, {Value: []byte{1}}, {Value: make([]byte, 17)}} {
		_, err = c.ReadAccount(ctx, &pb.GetWalletDetailsRequest{Id: bad})
		code(t, err, codes.InvalidArgument)
	}
	_, err = c.CreateSociety(ctx, &pb.CreateSocietyRequest{Name: "  "})
	code(t, err, codes.InvalidArgument)
	_, err = c.CreateBudget(ctx, &pb.CreateBudgetRequest{SocietyId: uid(), OwnerId: uid()})
	code(t, err, codes.NotFound)
	funded, err := c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 100})
	if err != nil || len(funded.GetTransactionId().GetValue()) != 16 {
		t.Fatal("root funding", err)
	}
	moved, err := c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: b.Id, Amount: 60})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := c.SendBetweenBudgets(ctx, &pb.SendRequest{PayerId: b.Id, PayeeId: b2.Id, Amount: 10})
	if err != nil {
		t.Fatal(err)
	}
	returned, err := c.PayAccountFromBudget(ctx, &pb.PaymentRequest{PayerId: b2.Id, PayeeId: a.Id, Amount: 5})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.PayRootFromAccount(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 5})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: foreign.Id, Amount: 1})
	code(t, err, codes.PermissionDenied)
	_, err = c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: b.Id, Amount: 1000})
	code(t, err, codes.FailedPrecondition)
	_, err = c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: b.Id})
	code(t, err, codes.InvalidArgument)
	_, err = c.SendBetweenBudgets(ctx, &pb.SendRequest{PayerId: b.Id, PayeeId: b.Id, Amount: 1})
	code(t, err, codes.InvalidArgument)
	hist, err := c.GetSocietyTransfers(ctx, &pb.SocietyTransfersRequest{SocietyId: s.Id})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Transfers) != 5 {
		t.Fatalf("logical history count %d", len(hist.Transfers))
	}
	contains(t, hist, moved.TransactionId, a.Id, b.Id)
	contains(t, hist, sent.TransactionId, b.Id, b2.Id)
	contains(t, hist, returned.TransactionId, b2.Id, a.Id)
	ah, err := c.GetAccountTransfers(ctx, &pb.TransfersRequest{Id: a.Id})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, ah, moved.TransactionId, a.Id, b.Id)
	bh, err := c.GetBudgetTransfers(ctx, &pb.TransfersRequest{Id: b.Id})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, bh, moved.TransactionId, a.Id, b.Id)
	other, err := c.GetSocietyTransfers(ctx, &pb.SocietyTransfersRequest{SocietyId: s2.Id})
	if err != nil || len(other.GetTransfers()) != 0 {
		t.Fatal("society history leakage", err)
	}
	bank, err := c.CreateBankDetails(ctx, &pb.CreateBankDetailsRequest{AccountId: a.Id, Bsb: "062-000", AccountNumber: "00123456", AccountHolderName: "Example Holder"})
	if err != nil {
		t.Fatal(err)
	}
	if bank.Bsb != "062-000" || bank.MaskedAccountNumber != "****3456" {
		t.Fatal("mask/normalisation")
	}
	_, err = c.CreateBankDetails(ctx, &pb.CreateBankDetailsRequest{AccountId: a.Id, Bsb: "062000", AccountNumber: "123456", AccountHolderName: "x"})
	code(t, err, codes.AlreadyExists)
	_, err = c.ReadBankDetails(ctx, &pb.ReadBankDetailsRequest{AccountId: a.Id})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateBankDetails(ctx, &pb.CreateBankDetailsRequest{AccountId: b.Id, Bsb: "062000", AccountNumber: "123456", AccountHolderName: "x"})
	code(t, err, codes.InvalidArgument)
	_, err = c.UpdateBankDetails(ctx, &pb.UpdateBankDetailsRequest{AccountId: a.Id, Bsb: "bad", AccountNumber: "123456", AccountHolderName: "x"})
	code(t, err, codes.InvalidArgument)
	_, err = c.UpdateBankDetails(ctx, &pb.UpdateBankDetailsRequest{AccountId: a.Id, Bsb: "123456", AccountNumber: "987654321", AccountHolderName: "Updated"})
	if err != nil {
		t.Fatal(err)
	}
	bank, err = c.ReadBankDetails(ctx, &pb.ReadBankDetailsRequest{AccountId: a.Id})
	if err != nil || bank.MaskedAccountNumber != "****4321" || bank.AccountHolderName != "Updated" {
		t.Fatal("correction not visible", err)
	}
	aid, _ := uuid.FromBytes(a.Id.Value)
	var ciphertext []byte
	if err = p.QueryRow(ctx, `SELECT ciphertext FROM bank_details WHERE account_id=$1`, aid).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte("987654321")) || bytes.Contains(ciphertext, []byte("123456")) {
		t.Fatal("plaintext stored")
	}
	_, err = c.ArchiveBankDetails(ctx, &pb.ArchiveBankDetailsRequest{AccountId: a.Id})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ReadBankDetails(ctx, &pb.ReadBankDetailsRequest{AccountId: a.Id})
	code(t, err, codes.NotFound)
	var count int
	if err = p.QueryRow(ctx, `SELECT count(*) FROM bank_details WHERE account_id=$1`, aid).Scan(&count); err != nil || count != 0 {
		t.Fatal("bank row not deleted", err)
	}
	if err = p.QueryRow(ctx, `SELECT count(*) FROM bank_details_audit WHERE account_id=$1`, aid).Scan(&count); err != nil || count < 8 {
		t.Fatal("missing audit records", count, err)
	}
	role, err := pgxpool.New(ctx, os.Getenv("MM_BANK_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer role.Close()
	for _, query := range []string{`DELETE FROM bank_details_audit`, `UPDATE bank_details_audit SET action='bad'`, `TRUNCATE bank_details_audit`} {
		if _, err = role.Exec(ctx, query); err == nil {
			t.Fatal("audit mutation allowed")
		}
	}
	_, err = c.ArchiveBudget(ctx, &pb.ArchiveWalletRequest{Id: b.Id})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: b.Id, Amount: 1})
	code(t, err, codes.FailedPrecondition)
	_, err = c.ArchiveSociety(ctx, &pb.ArchiveSocietyRequest{Id: s.Id})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 1})
	code(t, err, codes.FailedPrecondition)
	_, err = c.CreateAccount(ctx, &pb.CreateAccountRequest{SocietyId: s.Id, OwnerId: uid()})
	code(t, err, codes.FailedPrecondition)
	hist, err = c.GetSocietyTransfers(ctx, &pb.SocietyTransfersRequest{SocietyId: s.Id})
	if err != nil || len(hist.GetTransfers()) != 5 {
		t.Fatal("archive lost history", err)
	}
}
func TestConcurrentOverdraft(t *testing.T) {
	ctx, c, _ := setup(t)
	s := society(t, ctx, c)
	a := account(t, ctx, c, s)
	b := budget(t, ctx, c, s)
	if _, err := c.PayAccountFromRoot(ctx, &pb.RootPaymentRequest{NonRootId: a.Id, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.PayBudgetFromAccount(ctx, &pb.PaymentRequest{PayerId: a.Id, PayeeId: b.Id, Amount: 1})
			if err == nil {
				ok.Add(1)
			} else if status.Code(err) != codes.FailedPrecondition {
				t.Errorf("unexpected concurrent error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 {
		t.Fatalf("successful spends=%d want 10", ok.Load())
	}
}
