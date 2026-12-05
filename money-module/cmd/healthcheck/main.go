package main

import (
	"context"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	h "google.golang.org/grpc/health/grpc_health_v1"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 2 {
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := grpc.NewClient(os.Args[1], grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		os.Exit(1)
	}
	defer c.Close()
	r, err := h.NewHealthClient(c).Check(ctx, &h.HealthCheckRequest{})
	if err != nil || r.Status != h.HealthCheckResponse_SERVING {
		os.Exit(1)
	}
}
