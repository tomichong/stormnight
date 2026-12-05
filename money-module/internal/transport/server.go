package transport

import (
	"context"
	"errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"money-module/internal/app"
	"money-module/internal/banking"
	"money-module/internal/domain"
	pb "warchest/protos/mm_pb"
)

type Server struct {
	pb.UnimplementedMoneyModuleServer
	App  *app.App
	Bank pb.MoneyModuleClient
}
type BankServer struct {
	pb.UnimplementedMoneyModuleServer
	Service *banking.Service
}

func Error(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Err()
	}
	var e *domain.Error
	if !errors.As(err, &e) {
		return status.Error(codes.Internal, "operation could not be completed")
	}
	codesByName := map[string]codes.Code{"InvalidArgument": codes.InvalidArgument, "NotFound": codes.NotFound, "FailedPrecondition": codes.FailedPrecondition, "PermissionDenied": codes.PermissionDenied, "AlreadyExists": codes.AlreadyExists, "ResourceExhausted": codes.ResourceExhausted, "Internal": codes.Internal}
	c, ok := codesByName[e.Code]
	if !ok {
		c = codes.Internal
	}
	return status.Error(c, e.Message)
}
func id(u *pb.UUID) (domain.ID, error) { return domain.ParseID(u.GetValue()) }
func wireID(id domain.ID) *pb.UUID     { return &pb.UUID{Value: append([]byte(nil), id[:]...)} }
func society(s domain.Society) *pb.Society {
	return &pb.Society{Id: wireID(s.ID), Name: s.Name, IsArchived: s.Archived}
}
func wallet(w domain.Wallet) *pb.WalletDetailsResponse {
	owner := pb.OwnerType_USER
	if w.OwnerType == "ORGANISATION" {
		owner = pb.OwnerType_ORG
	}
	kind := pb.WalletType_ACCOUNT
	if w.Kind == domain.Virtual {
		kind = pb.WalletType_BUDGET
	}
	return &pb.WalletDetailsResponse{Id: wireID(w.ID), SocietyId: wireID(w.SocietyID), OwnerId: wireID(w.OwnerID), OwnerType: owner, WalletType: kind, WalletName: w.Name, IsArchived: w.Archived}
}
func (h *Server) CreateSociety(ctx context.Context, r *pb.CreateSocietyRequest) (*pb.Society, error) {
	s, err := h.App.CreateSociety(ctx, r.GetName())
	if err != nil {
		return nil, Error(err)
	}
	return society(s), nil
}
func (h *Server) ReadSociety(ctx context.Context, r *pb.ReadSocietyRequest) (*pb.Society, error) {
	v, err := id(r.GetId())
	if err != nil {
		return nil, Error(err)
	}
	s, err := h.App.ReadSociety(ctx, v)
	if err != nil {
		return nil, Error(err)
	}
	return society(s), nil
}
func (h *Server) ArchiveSociety(ctx context.Context, r *pb.ArchiveSocietyRequest) (*pb.Society, error) {
	v, err := id(r.GetId())
	if err != nil {
		return nil, Error(err)
	}
	if err = h.App.Archive(ctx, v, nil); err != nil {
		return nil, Error(err)
	}
	s, err := h.App.ReadSociety(ctx, v)
	if err != nil {
		return nil, Error(err)
	}
	return society(s), nil
}
func (h *Server) createWallet(ctx context.Context, sid, oid *pb.UUID, name string, owner pb.OwnerType, kind domain.Kind) (*pb.WalletDetailsResponse, error) {
	s, err := id(sid)
	if err != nil {
		return nil, Error(err)
	}
	o, err := id(oid)
	if err != nil {
		return nil, Error(err)
	}
	ot := "USER"
	switch owner {
	case pb.OwnerType_USER:
	case pb.OwnerType_ORG:
		ot = "ORGANISATION"
	default:
		return nil, status.Error(codes.InvalidArgument, "invalid owner type")
	}
	w, err := h.App.CreateWallet(ctx, s, o, name, ot, kind)
	if err != nil {
		return nil, Error(err)
	}
	return wallet(w), nil
}
func (h *Server) CreateAccount(ctx context.Context, r *pb.CreateAccountRequest) (*pb.WalletDetailsResponse, error) {
	return h.createWallet(ctx, r.GetSocietyId(), r.GetOwnerId(), r.GetBudgetName(), r.GetOwnerType(), domain.Real)
}
func (h *Server) CreateBudget(ctx context.Context, r *pb.CreateBudgetRequest) (*pb.WalletDetailsResponse, error) {
	return h.createWallet(ctx, r.GetSocietyId(), r.GetOwnerId(), r.GetBudgetName(), r.GetOwnerType(), domain.Virtual)
}
func (h *Server) readWallet(ctx context.Context, u *pb.UUID, kind domain.Kind, archive bool) (*pb.WalletDetailsResponse, error) {
	v, err := id(u)
	if err != nil {
		return nil, Error(err)
	}
	if archive {
		if err = h.App.Archive(ctx, v, &kind); err != nil {
			return nil, Error(err)
		}
	}
	w, err := h.App.ReadWallet(ctx, v, kind)
	if err != nil {
		return nil, Error(err)
	}
	return wallet(w), nil
}
func (h *Server) ReadAccount(ctx context.Context, r *pb.GetWalletDetailsRequest) (*pb.WalletDetailsResponse, error) {
	return h.readWallet(ctx, r.GetId(), domain.Real, false)
}
func (h *Server) ReadBudget(ctx context.Context, r *pb.GetWalletDetailsRequest) (*pb.WalletDetailsResponse, error) {
	return h.readWallet(ctx, r.GetId(), domain.Virtual, false)
}
func (h *Server) ArchiveAccount(ctx context.Context, r *pb.ArchiveWalletRequest) (*pb.WalletDetailsResponse, error) {
	return h.readWallet(ctx, r.GetId(), domain.Real, true)
}
func (h *Server) ArchiveBudget(ctx context.Context, r *pb.ArchiveWalletRequest) (*pb.WalletDetailsResponse, error) {
	return h.readWallet(ctx, r.GetId(), domain.Virtual, true)
}
func (h *Server) pay(ctx context.Context, r *pb.PaymentRequest, k domain.PaymentKind) (*pb.PaymentResponse, error) {
	payer, err := id(r.GetPayerId())
	if err != nil {
		return nil, Error(err)
	}
	payee, err := id(r.GetPayeeId())
	if err != nil {
		return nil, Error(err)
	}
	tx, err := h.App.Pay(ctx, k, payer, payee, r.GetAmount())
	if err != nil {
		return nil, Error(err)
	}
	return &pb.PaymentResponse{TransactionId: wireID(tx), Status: pb.Status_PASSED}, nil
}
func (h *Server) PayAccountFromBudget(ctx context.Context, r *pb.PaymentRequest) (*pb.PaymentResponse, error) {
	return h.pay(ctx, r, domain.BudgetToAccount)
}
func (h *Server) PayBudgetFromAccount(ctx context.Context, r *pb.PaymentRequest) (*pb.PaymentResponse, error) {
	return h.pay(ctx, r, domain.AccountToBudget)
}
func (h *Server) root(ctx context.Context, r *pb.RootPaymentRequest, k domain.PaymentKind) (*pb.PaymentResponse, error) {
	v, err := id(r.GetNonRootId())
	if err != nil {
		return nil, Error(err)
	}
	payer, payee := v, domain.ID{}
	if k == domain.RootIn {
		payer, payee = payee, payer
	}
	tx, err := h.App.Pay(ctx, k, payer, payee, r.GetAmount())
	if err != nil {
		return nil, Error(err)
	}
	return &pb.PaymentResponse{TransactionId: wireID(tx), Status: pb.Status_PASSED}, nil
}
func (h *Server) PayAccountFromRoot(ctx context.Context, r *pb.RootPaymentRequest) (*pb.PaymentResponse, error) {
	return h.root(ctx, r, domain.RootIn)
}
func (h *Server) PayRootFromAccount(ctx context.Context, r *pb.RootPaymentRequest) (*pb.PaymentResponse, error) {
	return h.root(ctx, r, domain.RootOut)
}
func (h *Server) SendBetweenBudgets(ctx context.Context, r *pb.SendRequest) (*pb.SendResponse, error) {
	p, err := h.pay(ctx, &pb.PaymentRequest{PayerId: r.GetPayerId(), PayeeId: r.GetPayeeId(), Amount: r.GetAmount()}, domain.BudgetSend)
	if err != nil {
		return nil, err
	}
	return &pb.SendResponse{TransactionId: p.TransactionId, Status: p.Status}, nil
}
func (h *Server) history(ctx context.Context, u *pb.UUID, kind *domain.Kind) (*pb.TransfersResponse, error) {
	v, err := id(u)
	if err != nil {
		return nil, Error(err)
	}
	items, err := h.App.History(ctx, v, kind)
	if err != nil {
		return nil, Error(err)
	}
	out := &pb.TransfersResponse{Transfers: make([]*pb.Transfer, 0, len(items))}
	for _, t := range items {
		out.Transfers = append(out.Transfers, &pb.Transfer{TransferId: wireID(t.ID), Sender: wireID(t.Sender), Receiver: wireID(t.Receiver)})
	}
	return out, nil
}
func (h *Server) GetSocietyTransfers(ctx context.Context, r *pb.SocietyTransfersRequest) (*pb.TransfersResponse, error) {
	return h.history(ctx, r.GetSocietyId(), nil)
}
func (h *Server) GetAccountTransfers(ctx context.Context, r *pb.TransfersRequest) (*pb.TransfersResponse, error) {
	k := domain.Real
	return h.history(ctx, r.GetId(), &k)
}
func (h *Server) GetBudgetTransfers(ctx context.Context, r *pb.TransfersRequest) (*pb.TransfersResponse, error) {
	k := domain.Virtual
	return h.history(ctx, r.GetId(), &k)
}

func (h *Server) CreateBankDetails(ctx context.Context, r *pb.CreateBankDetailsRequest) (*pb.BankDetailsResponse, error) {
	return h.Bank.CreateBankDetails(ctx, r)
}
func (h *Server) ReadBankDetails(ctx context.Context, r *pb.ReadBankDetailsRequest) (*pb.BankDetailsResponse, error) {
	return h.Bank.ReadBankDetails(ctx, r)
}
func (h *Server) UpdateBankDetails(ctx context.Context, r *pb.UpdateBankDetailsRequest) (*pb.BankDetailsResponse, error) {
	return h.Bank.UpdateBankDetails(ctx, r)
}
func (h *Server) ArchiveBankDetails(ctx context.Context, r *pb.ArchiveBankDetailsRequest) (*emptypb.Empty, error) {
	return h.Bank.ArchiveBankDetails(ctx, r)
}
func (h *BankServer) bank(ctx context.Context, u *pb.UUID, action string, in domain.BankInput) (*pb.BankDetailsResponse, error) {
	v, err := id(u)
	if err != nil {
		if auditErr := h.Service.AuditFailure(nil, action, err); auditErr != nil {
			return nil, Error(auditErr)
		}
		return nil, Error(err)
	}
	out, err := h.Service.Do(ctx, v, action, in)
	if err != nil {
		return nil, Error(err)
	}
	return &pb.BankDetailsResponse{AccountId: wireID(out.AccountID), Bsb: out.BSB, MaskedAccountNumber: out.MaskedAccountNumber, AccountHolderName: out.Holder}, nil
}
func (h *BankServer) CreateBankDetails(ctx context.Context, r *pb.CreateBankDetailsRequest) (*pb.BankDetailsResponse, error) {
	return h.bank(ctx, r.GetAccountId(), "CREATE", domain.BankInput{BSB: r.GetBsb(), AccountNumber: r.GetAccountNumber(), Holder: r.GetAccountHolderName()})
}
func (h *BankServer) ReadBankDetails(ctx context.Context, r *pb.ReadBankDetailsRequest) (*pb.BankDetailsResponse, error) {
	return h.bank(ctx, r.GetAccountId(), "READ", domain.BankInput{})
}
func (h *BankServer) UpdateBankDetails(ctx context.Context, r *pb.UpdateBankDetailsRequest) (*pb.BankDetailsResponse, error) {
	return h.bank(ctx, r.GetAccountId(), "UPDATE", domain.BankInput{BSB: r.GetBsb(), AccountNumber: r.GetAccountNumber(), Holder: r.GetAccountHolderName()})
}
func (h *BankServer) ArchiveBankDetails(ctx context.Context, r *pb.ArchiveBankDetailsRequest) (*emptypb.Empty, error) {
	_, err := h.bank(ctx, r.GetAccountId(), "ARCHIVE", domain.BankInput{})
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}
