package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/toustifer/agentflow/pkg/engine"
	lwserver "github.com/toustifer/agentflow/pkg/server"
)

// Populated by -ldflags at release build time.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func init() {
	lwserver.SetBuildInfo(version, commit, date)
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-V":
			fmt.Printf("agentflow %s (commit %s, built %s)\n", version, commit, date)
			return
		case "version-json":
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{
				"version": version,
				"commit":  commit,
				"date":    date,
			})
			return
		case "archive-reviews":
			if len(os.Args) != 4 {
				log.Fatal("usage: agentflow archive-reviews <source.db> <new.db>")
			}
			n, err := engine.ArchiveReviews(context.Background(), os.Args[2], os.Args[3])
			if err != nil {
				log.Fatalf("archive reviews: %v", err)
			}
			fmt.Printf("Archived %d reviews in %s\n", n, os.Args[3])
			return
		case "stdio":
			if err := runMCPStdio(); err != nil {
				log.Fatalf("mcp server exited: %v", err)
			}
			return
		case "file":
			if len(os.Args) < 3 {
				log.Fatal("usage: agentflow file <path>")
			}
			if err := runFile(os.Args[2]); err != nil {
				log.Fatalf("file: %v", err)
			}
			return
		case "help", "--help", "-h":
			fmt.Print(`agentflow — local orchestration MCP

Usage:
  agentflow archive-reviews <source.db> <new.db>  Export a compact database snapshot
  agentflow stdio           Run MCP over stdin/stdout (Claude Code)
  agentflow version         Print version
  agentflow version-json    Print version as JSON
  agentflow file <path>     One-shot JSON-RPC file mode
  agentflow                 Start HTTP health server (dev)

`)
			return
		default:
			// Unknown subcommand: do NOT fall into HTTP server (old behaviour hung update checks).
			fmt.Fprintf(os.Stderr, "unknown command %q (try: stdio | version | help)\n", os.Args[1])
			os.Exit(2)
		}
	}
	if err := runHTTP(); err != nil {
		log.Fatalf("agentflow startup failed: %v", err)
	}
}

func runFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	components, err := buildComponents()
	if err != nil {
		return err
	}
	defer components.close()

	var req rpcRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return err
	}

	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	out, callErr := components.server.Handle(context.Background(), req.Method, req.Params)
	if callErr != nil {
		resp.Error = &rpcError{Code: -32603, Message: callErr.Error()}
	} else {
		resp.Result = map[string]any{"content": []any{map[string]any{"type": "text", "text": formatToolResult(out)}}}
	}
	payload, _ := json.Marshal(resp)
	fmt.Print(string(payload))
	return nil
}

func runHTTP() error {
	fmt.Println("╔══════════════════════════════════════════╗")
	fmt.Println("║  agentflow - Temporal lightweight engine ║")
	fmt.Println("╚══════════════════════════════════════════╝")
	fmt.Println()

	components, err := buildComponents()
	if err != nil {
		return err
	}
	defer components.close()

	fmt.Println("[1/3] Lightweight engine and server assembled")
	fmt.Printf("  ✓ Engine ready: %T\n", components.engine)
	fmt.Printf("  ✓ Server ready: %T\n", components.server)
	fmt.Printf("  ✓ Server tools (%d): %s\n", len(components.tools), strings.Join(toolNames(components.tools), ", "))
	fmt.Printf("  ✓ Persistence probe: %s\n", components.backendName)

	fmt.Println("\n[2/3] Starting HTTP health endpoint...")

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":  "ok",
			"store":   "sqlite-in-memory",
			"backend": components.backendName,
		})
	})

	mux.HandleFunc("/api/v1/namespaces", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"namespaces": []string{},
			"note":       "agentflow v0.1 - Temporal persistence engine",
		})
	})

	httpServer := &http.Server{Addr: "127.0.0.1:9600", Handler: mux}

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		fmt.Println("\nShutting down...")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}()

	fmt.Println("\n[3/3] agentflow ready")
	fmt.Println("  ┌───────────────────────────────────┐")
	fmt.Println("  │  HTTP :9600 (health + future API) │")
	fmt.Println("  │  MCP    (assembled, not served)   │")
	fmt.Println("  └───────────────────────────────────┘")
	fmt.Println()
	fmt.Printf("Backend: %s\n", components.backendName)

	if err := httpServer.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func runMCPStdio() error {
	var components *runtimeComponents
	defer func() { components.close() }()
	return lwserver.ServeMCPOnDemand(context.Background(), os.Stdin, os.Stdout, func() (*lwserver.Server, error) {
		var err error
		components, err = buildComponents()
		if err != nil {
			return nil, err
		}
		return components.server, nil
	})
}

type runtimeComponents struct {
	engine      *engine.Engine
	server      *lwserver.Server
	tools       []lwserver.ToolSpec
	backendName string
}

func buildComponents() (*runtimeComponents, error) {
	dbPath := os.Getenv("AGENTFLOW_DB_PATH")
	if dbPath == "" {
		tmpDir := os.Getenv("TMPDIR")
		if tmpDir == "" {
			tmpDir = os.Getenv("TEMP")
		}
		if tmpDir == "" {
			tmpDir = os.TempDir()
		}
		dbPath = filepath.Join(tmpDir, "agentflow.db")
	}
	backendName := "sqlite-file"
	if dbPath == ":memory:" {
		backendName = "sqlite-in-memory"
	}
	cfg := engine.NewEngineConfig{
		DBPath:        dbPath,
		InlineReviews: os.Getenv("AGENTFLOW_INLINE_REVIEWS") == "1",
	}

	eng, err := engine.NewEngine(cfg)
	if err != nil {
		return nil, err
	}

	srv, err := lwserver.New(eng, lwserver.Config{})
	if err != nil {
		_ = eng.Close()
		return nil, err
	}

	return &runtimeComponents{
		engine:      eng,
		server:      srv,
		tools:       srv.Tools(),
		backendName: backendName,
	}, nil
}

func (c *runtimeComponents) close() {
	if c == nil {
		return
	}
	if err := c.engine.Close(); err != nil {
		log.Printf("engine shutdown error: %v", err)
	}
}

func toolNames(tools []lwserver.ToolSpec) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

type rpcRequest = lwserver.RPCRequest
type rpcResponse = lwserver.RPCResponse
type rpcError = lwserver.RPCError

func formatToolResult(v any) string {
	return lwserver.FormatToolResult(v)
}

// serveMCP runs the MCP server loop over stdio with auto-detect adaptive framing
// (supporting both Content-Length headers and Newline-delimited JSON).
func serveMCP(ctx context.Context, in io.Reader, out io.Writer, srv *lwserver.Server) error {
	return lwserver.ServeMCP(ctx, in, out, srv)
}

// readMCPMessage reads one MCP frame, delegating to the auto-detecting reader in lwserver.
func readMCPMessage(reader *bufio.Reader) ([]byte, error) {
	body, _, err := lwserver.ReadMCPMessage(reader)
	return body, err
}

// writeMCPMessage writes one standard MCP stdio frame around payload.
func writeMCPMessage(out io.Writer, payload []byte) error {
	return lwserver.WriteMCPMessage(out, payload, lwserver.FramingContentLength)
}
