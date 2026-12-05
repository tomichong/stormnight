package runtime

import (
	"context"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"testing"
)

func TestHistoryAdmissionLeavesPaymentCapacity(t *testing.T) {
	m := &Metrics{RPC: map[string]*sample{}}
	intercept := m.Interceptor(4, 1)
	history := &grpc.UnaryServerInfo{FullMethod: "/money_module.MoneyModule/GetAccountTransfers"}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_, _ = intercept(context.Background(), nil, history, func(context.Context, any) (any, error) { close(entered); <-release; return nil, nil })
	}()
	<-entered
	defer func() { close(release); <-done }()
	_, err := intercept(context.Background(), nil, history, func(context.Context, any) (any, error) { t.Error("excess history admitted"); return nil, nil })
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("history error: %v", err)
	}
	called := false
	_, err = intercept(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/money_module.MoneyModule/PayAccountFromRoot"}, func(context.Context, any) (any, error) { called = true; return nil, nil })
	if err != nil || !called {
		t.Fatal("history blocked payment admission", err)
	}
}
