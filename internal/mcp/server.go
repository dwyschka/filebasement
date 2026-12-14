// Package mcp exposes Filebasement to AI assistants through the Model Context
// Protocol (MCP) over Streamable HTTP: one endpoint, JSON-RPC 2.0, tools only.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/filebasement/filebasement/internal/config"
	"github.com/filebasement/filebasement/internal/engine"
	"github.com/filebasement/filebasement/internal/store"
)

// Protocol versions this server speaks, newest first.
var supportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

const defaultVersion = "2025-06-18"

// Authenticator resolves the caller of a request. The web layer supplies one
// that accepts a bearer token or an existing browser session.
type Authenticator func(r *http.Request) (*store.User, bool)

// Server implements the MCP JSON-RPC surface.
type Server struct {
	Store  *store.Store
	Engine *engine.Engine
	Cfg    *config.Config
	Log    *slog.Logger
	auth   Authenticator

	tools []*tool
	once  sync.Once
}

// New builds the MCP server.
func New(st *store.Store, eng *engine.Engine, cfg *config.Config, logger *slog.Logger, auth Authenticator) *Server {
	s := &Server{Store: st, Engine: eng, Cfg: cfg, Log: logger, auth: auth}
	s.registerTools()
	return s
}

// --- JSON-RPC types --------------------------------------------------------

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// JSON-RPC error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

func (r *rpcResponse) isNotification() bool { return len(r.ID) == 0 }

// contentBlock is one entry of a tool result.
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type callToolResult struct {
	Content           []contentBlock `json:"content"`
	StructuredContent any            `json:"structuredContent,omitempty"`
	IsError           bool           `json:"isError"`
}

// --- HTTP ------------------------------------------------------------------

// Handler serves MCP over Streamable HTTP: POST carries JSON-RPC, GET is not
// used (this server never pushes messages on its own).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Cfg.MCPEnabled {
			writeRPCError(w, http.StatusNotFound, nil, codeInvalidRequest, "the MCP endpoint is disabled")
			return
		}

		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Allow", "POST, DELETE")
			writeRPCError(w, http.StatusMethodNotAllowed, nil, codeInvalidRequest,
				"this MCP server is stateless; send JSON-RPC requests with POST")
			return
		case http.MethodDelete:
			// Session termination: nothing to clean up in a stateless server.
			w.WriteHeader(http.StatusNoContent)
			return
		case http.MethodPost:
		default:
			w.Header().Set("Allow", "POST, DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		user, ok := s.authenticate(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="filebasement"`)
			writeRPCError(w, http.StatusUnauthorized, nil, codeInvalidRequest,
				"missing or invalid credentials: send a Filebasement API token as a bearer token")
			return
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, nil, codeParseError, "cannot read the request body")
			return
		}
		if len(strings.TrimSpace(string(body))) == 0 {
			writeRPCError(w, http.StatusBadRequest, nil, codeParseError, "empty request body")
			return
		}

		trimmed := strings.TrimSpace(string(body))
		if strings.HasPrefix(trimmed, "[") {
			var batch []rpcRequest
			if err := json.Unmarshal(body, &batch); err != nil {
				writeRPCError(w, http.StatusBadRequest, nil, codeParseError, "invalid JSON: "+err.Error())
				return
			}
			responses := make([]rpcResponse, 0, len(batch))
			for i := range batch {
				if resp := s.dispatch(r.Context(), user, &batch[i]); resp != nil {
					responses = append(responses, *resp)
				}
			}
			if len(responses) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			writeRawJSON(w, http.StatusOK, responses)
			return
		}

		var req rpcRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeRPCError(w, http.StatusBadRequest, nil, codeParseError, "invalid JSON: "+err.Error())
			return
		}

		resp := s.dispatch(r.Context(), user, &req)
		if resp == nil {
			// A notification: acknowledge without a body.
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeRawJSON(w, http.StatusOK, resp)
	})
}

// authenticate accepts an API token or a signed-in browser session.
func (s *Server) authenticate(r *http.Request) (*store.User, bool) {
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		secret := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		if secret != "" {
			if user, err := s.Store.UserForAPIToken(r.Context(), secret); err == nil {
				return user, true
			}
			return nil, false
		}
	}
	if s.auth != nil {
		return s.auth(r)
	}
	return nil, false
}

// dispatch handles one JSON-RPC message. A nil result means "notification".
func (s *Server) dispatch(ctx context.Context, user *store.User, req *rpcRequest) *rpcResponse {
	if req.Method == "" {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: codeInvalidRequest, Message: "missing method"}}
	}

	// Notifications carry no id and expect no answer.
	notification := len(req.ID) == 0

	switch req.Method {
	case "initialize":
		return s.initialize(req)
	case "notifications/initialized", "notifications/cancelled", "initialized":
		return nil
	case "ping":
		if notification {
			return nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		if notification {
			return nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": s.toolDescriptors()}}
	case "tools/call":
		return s.callTool(ctx, user, req)
	case "resources/list":
		if notification {
			return nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": []any{}}}
	case "prompts/list":
		if notification {
			return nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"prompts": []any{}}}
	}

	if notification {
		return nil
	}
	return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{
		Code:    codeMethodNotFound,
		Message: fmt.Sprintf("method %q is not supported", req.Method),
	}}
}

func (s *Server) initialize(req *rpcRequest) *rpcResponse {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &params)
	}

	version := defaultVersion
	for _, candidate := range supportedVersions {
		if params.ProtocolVersion == candidate {
			version = candidate
			break
		}
	}

	return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    "Filebasement",
			"version": s.Cfg.Version,
			"title":   "Filebasement rsync management",
		},
		"instructions": s.instructions(),
	}}
}

func (s *Server) instructions() string {
	return strings.TrimSpace(fmt.Sprintf(`%s manages preconfigured rsync transfers.
Use list_sync_jobs to see the jobs (source, destination, last run), get_sync_job for
schedules and recent runs, and trigger_sync to start one. Runs are asynchronous:
poll get_run until the status is success, failed or cancelled. Use list_runs to look
at history, get_run for the rsync output, cancel_run to stop a run in progress and
list_remotes to see the SSH endpoints. Write tools need an operator or administrator
token. Schedules are five-field cron expressions evaluated in the server timezone.`,
		s.Cfg.AppName))
}

// --- helpers ---------------------------------------------------------------

func writeRawJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeRawJSON(w, status, rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}})
}

// errTool signals a tool-level failure that is reported inside the result.
type errTool struct{ message string }

func (e errTool) Error() string { return e.message }

func toolError(format string, args ...any) error {
	return errTool{message: fmt.Sprintf(format, args...)}
}

func asToolError(err error) string {
	var te errTool
	if errors.As(err, &te) {
		return te.message
	}
	if errors.Is(err, store.ErrNotFound) {
		return "not found"
	}
	return err.Error()
}
