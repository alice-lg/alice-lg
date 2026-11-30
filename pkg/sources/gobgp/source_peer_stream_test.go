package gobgp

import (
	"context"
	"net"
	"testing"

	gobgpapi "github.com/osrg/gobgp/v3/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const peerStreamProcessingTimeout = 5

// The one peer the fake GoBGP API server lists.
var peerStreamPeer = &gobgpapi.Peer{
	Conf:   &gobgpapi.PeerConf{NeighborAddress: "192.0.2.1", PeerAsn: 64496},
	State:  &gobgpapi.PeerState{NeighborAddress: "192.0.2.1", PeerAsn: 64496},
	Timers: &gobgpapi.Timers{State: &gobgpapi.TimersState{}},
}

// A GoBGP API server that lists one peer and no paths. With failing
// set, the peer stream ends with an error after the peer.
type peerStreamServer struct {
	gobgpapi.UnimplementedGobgpApiServer
	failing bool
}

func (s *peerStreamServer) ListPeer(
	_ *gobgpapi.ListPeerRequest,
	stream gobgpapi.GobgpApi_ListPeerServer,
) error {
	if err := stream.Send(&gobgpapi.ListPeerResponse{Peer: peerStreamPeer}); err != nil {
		return err
	}
	if s.failing {
		return status.Error(codes.Unavailable, "peer table unavailable")
	}
	return nil
}

func (s *peerStreamServer) ListPath(
	_ *gobgpapi.ListPathRequest,
	_ gobgpapi.GobgpApi_ListPathServer,
) error {
	return nil
}

func startPeerStreamServer(t *testing.T, failing bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	gobgpapi.RegisterGobgpApiServer(server, &peerStreamServer{failing: failing})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

// callWithoutPanic runs call and reports a panic as a test error.
func callWithoutPanic(t *testing.T, name string, call func() error) (panicked bool, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panicked: %v", name, r)
			panicked = true
		}
	}()
	return false, call()
}

func TestPeerStreamErrors(t *testing.T) {
	neighborID := PeerHash(peerStreamPeer)
	calls := []struct {
		name string
		call func(context.Context, *GoBGP) error
	}{
		{"Neighbors", func(ctx context.Context, src *GoBGP) error {
			_, err := src.Neighbors(ctx)
			return err
		}},
		{"NeighborsStatus", func(ctx context.Context, src *GoBGP) error {
			_, err := src.NeighborsStatus(ctx)
			return err
		}},
		{"AllRoutes", func(ctx context.Context, src *GoBGP) error {
			_, err := src.AllRoutes(ctx)
			return err
		}},
		{"RoutesReceived", func(ctx context.Context, src *GoBGP) error {
			_, err := src.RoutesReceived(ctx, neighborID)
			return err
		}},
	}
	cases := []struct {
		name     string
		failing  bool
		wantCode codes.Code
	}{
		{name: "peer stream ends", wantCode: codes.OK},
		{name: "peer stream fails", failing: true, wantCode: codes.Unavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := NewGoBGP(Config{
				Host:              startPeerStreamServer(t, tc.failing),
				Insecure:          true,
				ProcessingTimeout: peerStreamProcessingTimeout,
			})
			for _, c := range calls {
				panicked, err := callWithoutPanic(t, c.name, func() error {
					return c.call(context.Background(), src)
				})
				if panicked {
					continue
				}
				if code := status.Code(err); code != tc.wantCode {
					t.Errorf("%s: expected code %v, got error: %v", c.name, tc.wantCode, err)
				}
			}
		})
	}
}
