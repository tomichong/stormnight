package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"log"
	"net"
	"net/http"
	_ "net/http/pprof" // registers on http.DefaultServeMux, served only when MM_PPROF_ADDR is set
	"net/url"
	"os"
	"os/signal"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func Env(name, fallback string) string {
	if s := os.Getenv(name); s != "" {
		return s
	}
	return fallback
}
func Int(name string, defaultValue, minValue, maxValue int) (int, error) {
	s := os.Getenv(name)
	if s == "" {
		return defaultValue, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < minValue || v > maxValue {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return v, nil
}
func Pool(ctx context.Context, dsn string, max int) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid database configuration")
	}
	parsed, _ := url.Parse(dsn)
	if parsed == nil || !parsed.Query().Has("pool_max_conns") {
		cfg.MaxConns = int32(max)
	}
	cfg.MinConns = min(2, cfg.MaxConns)
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams["application_name"] = "money-module"
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err = p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

type sample struct {
	Count       uint64
	Errors      uint64
	TotalMicros uint64
	Buckets     [8]uint64
	ByCode      map[string]uint64
}
type Metrics struct {
	mu    sync.Mutex
	RPC   map[string]*sample
	Pools map[string]*pgxpool.Pool
	Extra func(context.Context) any
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var extra any
	if m.Extra != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		extra = m.Extra(ctx)
		cancel()
	}
	var memory goruntime.MemStats
	goruntime.ReadMemStats(&memory)
	m.mu.Lock()
	defer m.mu.Unlock()
	stats := map[string]any{}
	for k, p := range m.Pools {
		s := p.Stat()
		stats[k] = map[string]any{"acquired": s.AcquiredConns(), "total": s.TotalConns(), "wait_count": s.EmptyAcquireCount(), "acquire_ns": s.AcquireDuration().Nanoseconds()}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"rpc": m.RPC, "pools": stats, "app": extra, "go_heap_bytes": memory.HeapAlloc, "goroutines": goruntime.NumGoroutine(), "bucket_upper_us": []uint64{1000, 5000, 10000, 25000, 50000, 100000, 1000000}})
}
func (m *Metrics) Interceptor(limit int, historyLimits ...int) grpc.UnaryServerInterceptor {
	historyLimit := min(2, limit)
	if len(historyLimits) > 0 {
		historyLimit = min(historyLimits[0], limit)
	}
	historySlots := make(chan struct{}, historyLimit)
	slots := make(chan struct{}, limit)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (resp any, err error) {
		if strings.HasPrefix(info.FullMethod, "/grpc.") {
			return next(ctx, req)
		}
		start := time.Now()
		defer func() {
			if recover() != nil {
				resp = nil
				err = status.Error(codes.Internal, "unexpected server failure")
			}
			elapsed := uint64(time.Since(start).Microseconds())
			m.mu.Lock()
			s := m.RPC[info.FullMethod]
			if s == nil {
				s = &sample{ByCode: map[string]uint64{}}
				m.RPC[info.FullMethod] = s
			}
			s.Count++
			s.ByCode[status.Code(err).String()]++
			if err != nil {
				s.Errors++
			}
			s.TotalMicros += elapsed
			i := 0
			for _, b := range []uint64{1000, 5000, 10000, 25000, 50000, 100000, 1000000} {
				if elapsed <= b {
					break
				}
				i++
			}
			s.Buckets[i]++
			m.mu.Unlock()
		}()
		// Reject excess history before it occupies general request capacity.
		// Waiting here would let queued history calls starve payments.
		if strings.HasSuffix(info.FullMethod, "/GetAccountTransfers") || strings.HasSuffix(info.FullMethod, "/GetBudgetTransfers") || strings.HasSuffix(info.FullMethod, "/GetSocietyTransfers") {
			select {
			case historySlots <- struct{}{}:
				defer func() { <-historySlots }()
			default:
				return nil, status.Error(codes.ResourceExhausted, "history capacity exhausted")
			}
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return nil, status.Error(codes.ResourceExhausted, "server capacity exhausted")
		}
		return next(ctx, req)
	}
}
func NewServer(limit int, pools map[string]*pgxpool.Pool, historyLimits ...int) (*grpc.Server, *Metrics) {
	m := &Metrics{RPC: map[string]*sample{}, Pools: pools}
	s := grpc.NewServer(grpc.UnaryInterceptor(m.Interceptor(limit, historyLimits...)))
	return s, m
}
func Serve(s *grpc.Server, m *Metrics, address, diagnostics string, cleanup func(), failures ...<-chan error) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(s, healthServer)
	reflection.Register(s)
	metricsServer := &http.Server{Addr: diagnostics, Handler: m, ReadHeaderTimeout: 5 * time.Second}
	if diagnostics != "" {
		go func() {
			if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Print("diagnostics listener failed")
			}
		}()
	}
	// Profiling is off unless MM_PPROF_ADDR is set (e.g. 127.0.0.1:6060); never publish that port.
	if addr := os.Getenv("MM_PPROF_ADDR"); addr != "" {
		go func() {
			pprofServer := &http.Server{Addr: addr, Handler: http.DefaultServeMux, ReadHeaderTimeout: 5 * time.Second}
			if err := pprofServer.ListenAndServe(); err != nil {
				log.Print("pprof listener failed")
			}
		}()
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(listener) }()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	log.Printf("gRPC listening on %s", address)
	var failure <-chan error
	if len(failures) != 0 {
		failure = failures[0]
	}
	select {
	case err = <-done:
	case err = <-failure:
		healthServer.Shutdown()
		s.Stop()
	case <-signals:
		healthServer.Shutdown()
		drained := make(chan struct{})
		go func() { s.GracefulStop(); close(drained) }()
		select {
		case <-drained:
		case <-time.After(10 * time.Second):
			s.Stop()
		}
	}
	if cleanup != nil {
		cleanup()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = metricsServer.Shutdown(ctx)
	return err
}
