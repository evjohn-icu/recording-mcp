package mcpserver

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"recordingmcp/internal/plane"
	"time"
)

// RegisterScoped confines reads, feedback targets and projections to one profile.
func RegisterScoped(s *mcp.Server, service *plane.Service, clock func() time.Time, readOnly bool, scope string) {
	Register(s, service.Scoped(scope), clock, readOnly)
}
