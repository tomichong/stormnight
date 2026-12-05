package grpc

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "warchest/protos/mm_pb"
)

func TestHandlersRejectMalformedUUIDs(t *testing.T) {
	ctx := context.Background()
	// Svc is nil: validation must fail before the service layer is reached.
	h := &MoneyModuleHandler{}
	short := &pb.UUID{Value: []byte{1, 2, 3}}

	calls := map[string]func() error{
		"CreateAccount": func() error {
			_, err := h.CreateAccount(ctx, &pb.CreateAccountRequest{OwnerId: short})
			return err
		},
		"ReadAccount": func() error {
			_, err := h.ReadAccount(ctx, &pb.GetWalletDetailsRequest{Id: short})
			return err
		},
		"UpdateAccount": func() error {
			_, err := h.UpdateAccount(ctx, &pb.UpdateAccountRequest{Id: short})
			return err
		},
		"ArchiveAccount": func() error {
			_, err := h.ArchiveAccount(ctx, &pb.ArchiveWalletRequest{Id: short})
			return err
		},
		"CreateBudget": func() error {
			_, err := h.CreateBudget(ctx, &pb.CreateBudgetRequest{})
			return err
		},
		"ReadBudget": func() error {
			_, err := h.ReadBudget(ctx, &pb.GetWalletDetailsRequest{Id: short})
			return err
		},
		"UpdateBudget": func() error {
			_, err := h.UpdateBudget(ctx, &pb.UpdateBudgetRequest{
				Id:      &pb.UUID{Value: make([]byte, 16)},
				OwnerId: short,
			})
			return err
		},
		"ArchiveBudget": func() error {
			_, err := h.ArchiveBudget(ctx, &pb.ArchiveWalletRequest{})
			return err
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			if got := status.Code(call()); got != codes.InvalidArgument {
				t.Fatalf("expected InvalidArgument, got %s", got)
			}
		})
	}
}

func TestRecoveryInterceptorConvertsPanicToInternal(t *testing.T) {
	info := &grpc.UnaryServerInfo{FullMethod: "/money_module.MoneyModule/Test"}
	panicking := func(context.Context, any) (any, error) {
		panic("boom")
	}

	resp, err := RecoveryInterceptor(context.Background(), nil, info, panicking)
	if resp != nil {
		t.Fatalf("expected nil response, got %v", resp)
	}
	if got := status.Code(err); got != codes.Internal {
		t.Fatalf("expected Internal, got %s", got)
	}
}
