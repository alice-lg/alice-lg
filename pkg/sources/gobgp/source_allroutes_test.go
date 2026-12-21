package gobgp

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	gobgpapi "github.com/osrg/gobgp/v3/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/alice-lg/alice-lg/pkg/sources"
)

const pathsProcessingTimeout = 5

var pathsPeers = []string{"192.0.2.1", "192.0.2.2"}

// A GoBGP API server with two peers and no paths. Listing the
// paths of the failing peer answers with an error.
type pathsServer struct {
	gobgpapi.UnimplementedGobgpApiServer
	failing string
}

func (s *pathsServer) ListPeer(
	_ *gobgpapi.ListPeerRequest,
	stream gobgpapi.GobgpApi_ListPeerServer,
) error {
	for _, address := range pathsPeers {
		peer := &gobgpapi.Peer{State: &gobgpapi.PeerState{NeighborAddress: address}}
		if err := stream.Send(&gobgpapi.ListPeerResponse{Peer: peer}); err != nil {
			return err
		}
	}
	return nil
}

func (s *pathsServer) ListPath(
	req *gobgpapi.ListPathRequest,
	_ gobgpapi.GobgpApi_ListPathServer,
) error {
	if req.Name == s.failing {
		return status.Error(codes.Unavailable, "adj-in table unavailable")
	}
	return nil
}

func startPathsServer(t *testing.T, failing string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	gobgpapi.RegisterGobgpApiServer(server, &pathsServer{failing: failing})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

func TestAllRoutesWithFailedPeer(t *testing.T) {
	cases := []struct {
		name    string
		failing string
		wantErr string
	}{
		{name: "all peers answer"},
		{
			name:    "paths of one peer fail",
			failing: "192.0.2.2",
			wantErr: "routes of peer 192.0.2.2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := NewGoBGP(Config{
				Host:              startPathsServer(t, tc.failing),
				Insecure:          true,
				ProcessingTimeout: pathsProcessingTimeout,
			})

			res, err := src.AllRoutes(context.Background())

			if res == nil {
				t.Fatal("no routes dump returned")
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("expected a complete dump, got error: %v", err)
				}
				return
			}
			if !errors.Is(err, sources.ErrRoutesIncomplete) {
				t.Fatalf("expected an error wrapping ErrRoutesIncomplete, got: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error does not name the failed fetch %q: %v", tc.wantErr, err)
			}
		})
	}
}
