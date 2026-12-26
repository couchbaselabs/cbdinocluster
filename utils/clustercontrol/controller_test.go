package clustercontrol

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestAddNodeRetriesHTTP400(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`["Prepare join failed. Got HTTP status 500 from REST call post to https://node2:18091/engageCluster2."]`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctrl := &Controller{
		Logger:     zap.NewNop(),
		Endpoint:   srv.URL,
		retryDelay: 1 * time.Millisecond,
	}

	err := ctrl.AddNode(context.Background(), &AddNodeOptions{
		Address:  "node2",
		Services: []string{"kv"},
	})
	require.NoError(t, err)
	require.Equal(t, int32(2), calls.Load())
}

func TestAddNodeDoesNotRetryOther4xx(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(code)
			}))
			defer srv.Close()

			ctrl := &Controller{
				Logger:     zap.NewNop(),
				Endpoint:   srv.URL,
				retryDelay: 1 * time.Millisecond,
			}

			err := ctrl.AddNode(context.Background(), &AddNodeOptions{
				Address:  "node2",
				Services: []string{"kv"},
			})
			require.Error(t, err)
			require.Equal(t, int32(1), calls.Load())
		})
	}
}

func TestAddNodeExhaustsRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`["Prepare join failed."]`))
	}))
	defer srv.Close()

	ctrl := &Controller{
		Logger:     zap.NewNop(),
		Endpoint:   srv.URL,
		retryDelay: 1 * time.Millisecond,
	}

	err := ctrl.AddNode(context.Background(), &AddNodeOptions{
		Address:  "node2",
		Services: []string{"kv"},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed after 10 retries")
	require.Equal(t, int32(11), calls.Load())
}

func TestAddNodeHonorsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			cancel()
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	ctrl := &Controller{
		Logger:     zap.NewNop(),
		Endpoint:   srv.URL,
		retryDelay: 50 * time.Millisecond,
	}

	err := ctrl.AddNode(ctx, &AddNodeOptions{
		Address:  "node2",
		Services: []string{"kv"},
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, int32(1), calls.Load())
}

func TestOtherRequestsDoNotRetryHTTP400(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	ctrl := &Controller{
		Logger:     zap.NewNop(),
		Endpoint:   srv.URL,
		retryDelay: 1 * time.Millisecond,
	}

	err := ctrl.NodeInit(context.Background(), &NodeInitOptions{Hostname: "127.0.0.1"})
	require.Error(t, err)
	require.Equal(t, int32(1), calls.Load())
}
