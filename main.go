package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"

	"huey/internal/vault"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	httpUATAddr := flag.String("http-uat", "", "Run local-only HTTP UAT server on loopback address (e.g. 127.0.0.1:18442)")
	flag.Parse()

	app := NewApp()

	if addr := strings.TrimSpace(*httpUATAddr); addr != "" {
		if err := runHTTPUATServer(app, addr); err != nil {
			log.Fatalf("http-uat server failed: %v", err)
		}
		return
	}

	err := wails.Run(&options.App{
		Title:            "Huey Finance",
		Width:            1440,
		Height:           900,
		MinWidth:         1024,
		MinHeight:        700,
		WindowStartState: options.Maximised,
		BackgroundColour: &options.RGBA{R: 247, G: 247, B: 245, A: 255},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  app.startup,
		OnShutdown: app.shutdown,
		Bind: []any{
			app,
		},
		Mac: &mac.Options{
			TitleBar: mac.TitleBarDefault(),
			About: &mac.AboutInfo{
				Title:   "Huey Finance",
				Message: "Local-first encrypted desktop budgeting.\nAdiantum (XChaCha12-AES-NH-Poly1305) · Argon2id",
			},
		},
	})
	if err != nil {
		log.Fatalf("wails launch failed: %v", err)
	}
}

func normalizeLoopbackAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("invalid --http-uat address %q: %w", addr, err)
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", fmt.Errorf("--http-uat must bind to loopback only (127.0.0.1, localhost, or ::1), got %q", host)
	}
	return net.JoinHostPort(host, port), nil
}

func newHTTPUATHandler(app *App, staticFS fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": AppVersion})
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		handleHTTPUATRPC(app, w, r)
	})
	mux.Handle("/", http.FileServer(http.FS(staticFS)))
	return mux
}

func runHTTPUATServer(app *App, addr string) error {
	bindAddr, err := normalizeLoopbackAddr(addr)
	if err != nil {
		return err
	}
	distFS, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		return fmt.Errorf("embed frontend/dist: %w", err)
	}

	srv := &http.Server{
		Addr:              bindAddr,
		Handler:           newHTTPUATHandler(app, distFS),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
	}

	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return err
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		app.shutdown(ctx)
		_ = srv.Shutdown(ctx)
	}()

	log.Printf("Huey Finance HTTP UAT server listening on http://%s", ln.Addr().String())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type rpcRequest struct {
	Args []json.RawMessage `json:"args"`
}

type rpcResponse struct {
	Result any    `json:"result"`
	Error  string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func decodeArg[T any](args []json.RawMessage, idx int) (T, error) {
	var zero T
	if idx >= len(args) {
		return zero, fmt.Errorf("missing argument at index %d", idx)
	}
	if err := json.Unmarshal(args[idx], &zero); err != nil {
		return zero, fmt.Errorf("invalid argument %d: %w", idx, err)
	}
	return zero, nil
}

func isLoopbackHost(hostport string) bool {
	h := strings.TrimSpace(hostport)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	return h == "127.0.0.1" || strings.EqualFold(h, "localhost") || h == "::1"
}

func handleHTTPUATRPC(app *App, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, rpcResponse{Error: "POST required"})
		return
	}
	// Guard against DNS rebinding and cross-origin CSRF POSTs from external websites.
	if !isLoopbackHost(r.Host) {
		writeJSON(w, http.StatusForbidden, rpcResponse{Error: "non-loopback Host header rejected"})
		return
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !isLoopbackHost(u.Host) {
			writeJSON(w, http.StatusForbidden, rpcResponse{Error: "cross-origin request rejected"})
			return
		}
	}

	method := strings.TrimPrefix(r.URL.Path, "/api/")
	if method == "" || (method != "transactions/fx-rate" && strings.Contains(method, "/")) {
		writeJSON(w, http.StatusNotFound, rpcResponse{Error: "unknown RPC method"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 24*1024*1024)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{Error: fmt.Sprintf("read body: %v", err)})
		return
	}

	trimmedBody := strings.TrimSpace(string(body))
	if len(trimmedBody) > 0 {
		ct := strings.TrimSpace(r.Header.Get("Content-Type"))
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, rpcResponse{Error: "Content-Type must be application/json"})
			return
		}
	}

	if method == "transactions/fx-rate" {
		var payload struct {
			TxID   string            `json:"txId"`
			FXRate float64           `json:"fxRate"`
			Args   []json.RawMessage `json:"args"`
		}
		if len(trimmedBody) == 0 || json.Unmarshal(body, &payload) != nil {
			writeJSON(w, http.StatusBadRequest, rpcResponse{Error: "invalid JSON body: expected {txId, fxRate}"})
			return
		}
		txID, fxRate := payload.TxID, payload.FXRate
		if txID == "" && len(payload.Args) == 2 {
			var err1, err2 error
			txID, err1 = decodeArg[string](payload.Args, 0)
			fxRate, err2 = decodeArg[float64](payload.Args, 1)
			if err1 != nil || err2 != nil {
				writeJSON(w, http.StatusBadRequest, rpcResponse{Error: "invalid args for transactions/fx-rate"})
				return
			}
		}
		if callErr := app.UpdateTransactionFXRate(txID, fxRate); callErr != nil {
			writeJSON(w, http.StatusBadRequest, rpcResponse{Result: nil, Error: callErr.Error()})
			return
		}
		writeJSON(w, http.StatusOK, rpcResponse{Result: nil, Error: ""})
		return
	}

	var req rpcRequest
	if len(trimmedBody) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, rpcResponse{Error: fmt.Sprintf("invalid JSON body: %v", err)})
			return
		}
	}

	res, status, callErr := dispatchRPC(app, method, req.Args)
	if callErr != nil {
		writeJSON(w, status, rpcResponse{Result: nil, Error: callErr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rpcResponse{Result: res, Error: ""})
}

func dispatchRPC(app *App, method string, args []json.RawMessage) (any, int, error) {
	switch method {
	case "GetStartupState":
		return app.GetStartupState(), http.StatusOK, nil

	case "GetVaultChangeSeq":
		return app.GetVaultChangeSeq(), http.StatusOK, nil

	case "DetectVaults":
		return app.DetectVaults(), http.StatusOK, nil

	case "CreateVault":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		p, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pw, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreateVault(p, pw)
		return res, http.StatusBadRequest, err

	case "UnlockVault":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		p, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pw, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.UnlockVault(p, pw)
		return res, http.StatusBadRequest, err

	case "LockVault":
		return nil, http.StatusInternalServerError, app.LockVault()

	case "GetVaultInfo":
		res, err := app.GetVaultInfo()
		return res, http.StatusBadRequest, err

	case "ChangeVaultPassword":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		cur, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		nw, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.ChangeVaultPassword(cur, nw)

	case "RenameVault":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		newName, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.RenameVault(newName)
		return res, http.StatusBadRequest, err

	case "BrowseVaultFile":
		res, err := app.BrowseVaultFile()
		return res, http.StatusInternalServerError, err

	case "BrowseNewVaultPath":
		res, err := app.BrowseNewVaultPath()
		return res, http.StatusInternalServerError, err

	case "BrowseYNABFolder":
		res, err := app.BrowseYNABFolder()
		return res, http.StatusInternalServerError, err

	case "DetectYNAB4":
		return app.DetectYNAB4(), http.StatusOK, nil

	case "ScanYNAB4Folder":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		p, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ScanYNAB4Folder(p)
		return res, http.StatusBadRequest, err

	case "PreviewYNAB4":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		p, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.PreviewYNAB4(p)
		return res, http.StatusBadRequest, err

	case "ImportYNAB4":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		p, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		customName, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ImportYNAB4(p, customName)
		return res, http.StatusBadRequest, err

	case "ListBudgets":
		res, err := app.ListBudgets()
		return res, http.StatusBadRequest, err

	case "CreateBudget":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		name, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cc, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		defs, err := decodeArg[bool](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreateBudget(name, cc, defs)
		return res, http.StatusBadRequest, err

	case "DeleteBudget":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		id, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteBudget(id)

	case "RenameBudget":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		id, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		newName, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.RenameBudget(id, newName)
		return res, http.StatusBadRequest, err

	case "SetBaseCurrency":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		cc, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SetBaseCurrency(cc)
		return res, http.StatusBadRequest, err

	case "ListFXRates":
		res, err := app.ListFXRates()
		return res, http.StatusBadRequest, err

	case "SetFXRate":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		cc, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		rate, err := decodeArg[float64](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetFXRate(cc, rate)

	case "RefreshFXRates":
		res, err := app.RefreshFXRates()
		return res, http.StatusBadRequest, err

	case "GetBudgetMonth":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		month, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.GetBudgetMonth(bid, month)
		return res, http.StatusBadRequest, err

	case "SetCategoryBudget":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		month, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		bud, err := decodeArg[int64](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetCategoryBudget(bid, month, cid, bud)

	case "SetOverspendingHandling":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		month, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		handling, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetOverspendingHandling(bid, month, cid, handling)

	case "SetCategoryTarget":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		target, err := decodeArg[*int64](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetCategoryTarget(bid, cid, target)

	case "SetCategoryAutofill":
		if len(args) != 5 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 5, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		mode, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		target, err := decodeArg[*int64](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		avgMonths, err := decodeArg[int](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetCategoryAutofill(bid, cid, mode, target, avgMonths)

	case "SetCategorySavings":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		isSav, err := decodeArg[bool](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetCategorySavings(bid, cid, isSav)

	case "AutoBudgetMonth":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		month, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.AutoBudgetMonth(bid, month)
		return res, http.StatusBadRequest, err

	case "ListAccounts":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListAccounts(bid)
		return res, http.StatusBadRequest, err

	case "CreateAccount":
		if len(args) != 6 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 6, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accType, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cc, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		onBud, err := decodeArg[bool](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		startBal, err := decodeArg[int64](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreateAccount(bid, name, accType, cc, onBud, startBal)
		return res, http.StatusBadRequest, err

	case "UpdateAccount":
		if len(args) != 7 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 7, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accType, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cc, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		onBud, err := decodeArg[bool](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		hidden, err := decodeArg[bool](args, 6)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.UpdateAccount(bid, aid, name, accType, cc, onBud, hidden)

	case "DeleteAccount":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteAccount(bid, aid)

	case "ListCategoryGroups":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListCategoryGroups(bid)
		return res, http.StatusBadRequest, err

	case "CreateMasterCategory":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreateMasterCategory(bid, name)
		return res, http.StatusBadRequest, err

	case "UpdateMasterCategory":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		mcid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		hidden, err := decodeArg[bool](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.UpdateMasterCategory(bid, mcid, name, hidden)

	case "CreateCategory":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		mcid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreateCategory(bid, mcid, name)
		return res, http.StatusBadRequest, err

	case "UpdateCategory":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		hidden, err := decodeArg[bool](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.UpdateCategory(bid, cid, name, hidden)

	case "DeleteCategory":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteCategory(bid, cid)

	case "MergeCategories":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		srcID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		dstID, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.MergeCategories(bid, srcID, dstID)

	case "ListPayees":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListPayees(bid)
		return res, http.StatusBadRequest, err

	case "ListTransactions":
		if len(args) != 6 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 6, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		search, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		limit, err := decodeArg[int](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		offset, err := decodeArg[int](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListTransactions(bid, aid, search, cid, limit, offset)
		return res, http.StatusBadRequest, err

	case "SaveTransaction":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SaveTransactionRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SaveTransaction(req)
		return res, http.StatusBadRequest, err

	case "ToggleCleared":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ToggleCleared(bid, txID)
		return res, http.StatusBadRequest, err

	case "DeleteTransaction":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteTransaction(bid, txID)

	case "UpdateTransactionFXRate":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		txID, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		fxRate, err := decodeArg[float64](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.UpdateTransactionFXRate(txID, fxRate)

	case "ListScheduledTransactions":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListScheduledTransactions(bid, aid)
		return res, http.StatusBadRequest, err

	case "SaveScheduledTransaction":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SaveScheduledTransactionRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SaveScheduledTransaction(req)
		return res, http.StatusBadRequest, err

	case "DeleteScheduledTransaction":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteScheduledTransaction(bid, id)

	case "EnterScheduledTransactionNow":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.EnterScheduledTransactionNow(bid, id)
		return res, http.StatusBadRequest, err

	case "ProcessDueScheduledTransactions":
		if len(args) < 1 || len(args) > 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		asOfDate := ""
		if len(args) == 2 {
			asOfDate, err = decodeArg[string](args, 1)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.ProcessDueScheduledTransactions(bid, asOfDate)
		return res, http.StatusBadRequest, err

	case "GetReport":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		startM, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		endM, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.GetReport(bid, startM, endM)
		return res, http.StatusBadRequest, err

	case "GetAssetAllocation":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		newCash, err := decodeArg[int64](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.GetAssetAllocation(bid, newCash)
		return res, http.StatusBadRequest, err

	case "SaveAssetClass":
		if len(args) < 6 || len(args) > 8 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 8, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		color, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		targetBps, err := decodeArg[int64](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		sortOrder, err := decodeArg[int](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		assetKind := "variable"
		if len(args) >= 7 {
			assetKind, err = decodeArg[string](args, 6)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		targetFormula := ""
		if len(args) >= 8 {
			targetFormula, err = decodeArg[string](args, 7)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.SaveAssetClass(bid, id, name, color, targetBps, sortOrder, assetKind, targetFormula)
		return res, http.StatusBadRequest, err

	case "DeleteAssetClass":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteAssetClass(bid, id)

	case "SaveInvestmentHolding":
		if len(args) == 1 {
			req, err := decodeArg[vault.SaveInvestmentHoldingRequest](args, 0)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
			res, err := app.SaveInvestmentHolding(req)
			return res, http.StatusBadRequest, err
		}
		if len(args) != 10 && len(args) != 12 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 12, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accID, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ticker, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		clsID, err := decodeArg[string](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cc, err := decodeArg[string](args, 6)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		valMinor, err := decodeArg[int64](args, 7)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		useAccBal, err := decodeArg[bool](args, 8)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		notes, err := decodeArg[string](args, 9)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		var units float64
		var unitPriceMinor int64
		if len(args) == 12 {
			units, err = decodeArg[float64](args, 10)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
			unitPriceMinor, err = decodeArg[int64](args, 11)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.SaveInvestmentHolding(vault.SaveInvestmentHoldingRequest{
			BudgetID: bid, ID: id, AccountID: accID, Name: name, Ticker: ticker, AssetClassID: clsID,
			CurrencyCode: cc, ValueMinor: valMinor, UseAccountBalance: useAccBal, Notes: notes,
			Units: units, UnitPriceMinor: unitPriceMinor,
		})
		return res, http.StatusBadRequest, err

	case "RefreshHoldingPrices":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		hid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.RefreshHoldingPrices(bid, hid)
		return res, http.StatusBadRequest, err

	case "ListPriceFetchers":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListPriceFetchers(bid)
		return res, http.StatusBadRequest, err

	case "SavePriceFetcher":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		script, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SavePriceFetcher(bid, id, name, script)
		return res, http.StatusBadRequest, err

	case "DeletePriceFetcher":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeletePriceFetcher(bid, id)

	case "TestPriceFetcher":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		script, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ticker, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		params, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cur, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.TestPriceFetcher(script, ticker, params, cur)
		return res, http.StatusBadRequest, err

	case "SetAccountAllocationMode":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		mode, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetAccountAllocationMode(bid, accID, mode)

	case "DeleteInvestmentHolding":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteInvestmentHolding(bid, id)

	case "SaveAllocationTargets":
		if len(args) != 4 && len(args) != 5 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 5, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		userAge, err := decodeArg[int](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ageRule, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		targets, err := decodeArg[map[string]int64](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		var formulas map[string]string
		if len(args) == 5 {
			formulas, err = decodeArg[map[string]string](args, 4)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		return nil, http.StatusBadRequest, app.SaveAllocationTargets(bid, userAge, ageRule, targets, formulas)

	case "ListImportParsers":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListImportParsers(bid)
		return res, http.StatusBadRequest, err

	case "SaveImportParser":
		if len(args) != 7 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 7, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		desc, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accID, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ftypes, err := decodeArg[string](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		script, err := decodeArg[string](args, 6)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SaveImportParser(bid, id, name, desc, accID, ftypes, script)
		return res, http.StatusBadRequest, err

	case "DeleteImportParser":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteImportParser(bid, id)

	case "PreviewImportParser":
		if len(args) != 6 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 6, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		scriptOv, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accID, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		fname, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		b64, err := decodeArg[string](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.PreviewImportParser(bid, pid, scriptOv, accID, fname, b64)
		return res, http.StatusBadRequest, err

	case "ExecuteImportParser", "ExecuteImportParserSelected":
		if len(args) < 6 || len(args) > 7 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 6, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		accID, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		fname, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		b64, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		skipDups, err := decodeArg[bool](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		var selected []int
		if len(args) == 7 {
			selected, err = decodeArg[[]int](args, 6)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.ExecuteImportParserSelected(bid, pid, accID, fname, b64, skipDups, selected)
		return res, http.StatusBadRequest, err

	case "BulkUpdateTransactions":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txIDs, err := decodeArg[[]string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		patch, err := decodeArg[vault.BulkTransactionPatch](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.BulkUpdateTransactions(bid, txIDs, patch)
		return res, http.StatusBadRequest, err

	case "BulkDeleteTransactions":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txIDs, err := decodeArg[[]string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.BulkDeleteTransactions(bid, txIDs)
		return res, http.StatusBadRequest, err

	case "ListPayeesWithStats":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListPayeesWithStats(bid)
		return res, http.StatusBadRequest, err

	case "RenamePayee":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		newName, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.RenamePayee(bid, pid, newName)

	case "MergePayees":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		srcIDs, err := decodeArg[[]string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		targetID, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.MergePayees(bid, srcIDs, targetID)
		return res, http.StatusBadRequest, err

	case "MergePayeesIntoName":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		srcIDs, err := decodeArg[[]string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		targetName, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.MergePayeesIntoName(bid, srcIDs, targetName)
		return res, http.StatusBadRequest, err

	case "DeleteUnusedPayee":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteUnusedPayee(bid, pid)

	case "FindDuplicatePayees":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.FindDuplicatePayees(bid)
		return res, http.StatusBadRequest, err

	case "FindSimilarPayees":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		threshold, err := decodeArg[float64](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.FindSimilarPayees(bid, threshold)
		return res, http.StatusBadRequest, err

	case "ListAutomationHooks":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListAutomationHooks(bid)
		return res, http.StatusBadRequest, err

	case "SaveAutomationHook":
		if len(args) != 7 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 7, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		name, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ev, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		script, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		enabled, err := decodeArg[bool](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		priority, err := decodeArg[int](args, 6)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SaveAutomationHook(bid, id, name, ev, script, enabled, priority)
		return res, http.StatusBadRequest, err

	case "DeleteAutomationHook":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteAutomationHook(bid, id)

	case "ToggleAutomationHook":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		enabled, err := decodeArg[bool](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.ToggleAutomationHook(bid, id, enabled)

	case "TestAutomationHook":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		script, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		sampleTx, err := decodeArg[vault.AutomationTxEvent](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.TestAutomationHook(bid, script, sampleTx)
		return res, http.StatusBadRequest, err

	case "CreateBackupSnapshot":
		if len(args) < 1 || len(args) > 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		label, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		auto := false
		if len(args) == 2 {
			auto, err = decodeArg[bool](args, 1)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.CreateBackupSnapshot(label, auto)
		return res, http.StatusBadRequest, err

	case "ListBackupSnapshots":
		if len(args) != 0 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 0, len(args))
		}
		res, err := app.ListBackupSnapshots()
		return res, http.StatusBadRequest, err

	case "RestoreBackupSnapshot":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		id, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.RestoreBackupSnapshot(id)

	case "DeleteBackupSnapshot":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		id, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteBackupSnapshot(id)

	case "MoveCategory":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		mid, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		idx, err := decodeArg[int](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.MoveCategory(bid, cid, mid, idx)

	case "ReorderMasterCategory":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		mid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		idx, err := decodeArg[int](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.ReorderMasterCategory(bid, mid, idx)

	case "ApproveImportMatch":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ApproveImportMatch(bid, txID)
		return res, http.StatusBadRequest, err

	case "RejectImportMatch":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.RejectImportMatch(bid, txID)

	case "BulkApproveImportMatches":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ids, err := decodeArg[[]string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.BulkApproveImportMatches(bid, ids)
		return res, http.StatusBadRequest, err

	case "BulkRejectImportMatches":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		ids, err := decodeArg[[]string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.BulkRejectImportMatches(bid, ids)
		return res, http.StatusBadRequest, err

	case "AddCurrency":
		if len(args) < 2 || len(args) > 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		code, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		rate := 0.0
		if len(args) == 3 {
			rate, err = decodeArg[float64](args, 2)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		return nil, http.StatusBadRequest, app.AddCurrency(bid, code, rate)

	case "RemoveCurrency":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		code, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.RemoveCurrency(bid, code)

	case "ReconcileAccount":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.ReconcileAccountRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ReconcileAccount(req)
		return res, http.StatusBadRequest, err

	case "ExportStarlarkFile":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		fn, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		content, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ExportStarlarkFile(fn, content)
		return res, http.StatusBadRequest, err

	case "ReorderPlugin":
		if len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pluginType, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pluginID, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		targetIndex, err := decodeArg[int](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.ReorderPlugin(bid, pluginType, pluginID, targetIndex)

	case "SortPlugins":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pluginType, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		direction, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SortPlugins(bid, pluginType, direction)

	case "SetTransactionFlag":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		txID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		flagVal, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetTransactionFlag(bid, txID, flagVal)

	case "SetSubTransactionFlag":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		subTxID, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		flagVal, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetSubTransactionFlag(bid, subTxID, flagVal)

	case "GetAssets":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.GetAssets(bid)
		return res, http.StatusBadRequest, err

	case "SaveAsset":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SaveAssetRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SaveAsset(req)
		return res, http.StatusBadRequest, err

	case "DeleteAsset":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeleteAsset(bid, aid)

	case "RefreshAllPricesAndFX":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.RefreshAllPricesAndFX(bid)
		return res, http.StatusBadRequest, err

	case "GetAssetPriceHistory":
		if len(args) != 2 && len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		limit := 0
		if len(args) == 3 {
			limit, err = decodeArg[int](args, 2)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.GetAssetPriceHistory(bid, aid, limit)
		return res, http.StatusBadRequest, err

	case "UpsertAssetPrice":
		if len(args) != 6 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 6, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		aid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		date, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		priceMicros, err := decodeArg[int64](args, 3)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		rate, err := decodeArg[float64](args, 4)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		quoteCur, err := decodeArg[string](args, 5)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.UpsertAssetPrice(bid, aid, date, priceMicros, rate, quoteCur)

	case "GetPositions":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.GetPositions(bid)
		return res, http.StatusBadRequest, err

	case "CreatePosition":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.CreatePositionRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreatePosition(req)
		return res, http.StatusBadRequest, err

	case "UpdatePosition":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.UpdatePositionRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.UpdatePosition(req)
		return res, http.StatusBadRequest, err

	case "DeletePosition":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeletePosition(bid, pid)

	case "ReconcilePosition":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.ReconcilePositionRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ReconcilePosition(req)
		return res, http.StatusBadRequest, err

	case "RevaluePositionToMarket":
		if len(args) != 3 && len(args) != 4 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 4, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		pid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		date, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		memo := ""
		if len(args) == 4 {
			memo, err = decodeArg[string](args, 3)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.RevaluePositionToMarket(bid, pid, date, memo)
		return res, http.StatusBadRequest, err

	case "CreateTradeOrConvert":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.TradeOrConvertRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.CreateTradeOrConvert(req)
		return res, http.StatusBadRequest, err

	case "ListTransactionsFiltered":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.TransactionFilterRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListTransactionsFiltered(req)
		return res, http.StatusBadRequest, err

	case "SetCategoryAllocationAssetClass":
		if len(args) != 3 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 3, len(args))
		}
		bid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		cid, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		acid, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.SetCategoryAllocationAssetClass(bid, cid, acid)

	case "ListPortfolios":
		if len(args) != 0 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 0, len(args))
		}
		res, err := app.ListPortfolios()
		return res, http.StatusBadRequest, err

	case "SavePortfolio":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SavePortfolioRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SavePortfolio(req)
		return res, http.StatusBadRequest, err

	case "DeletePortfolio":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		id, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeletePortfolio(id)

	case "ListPortfolioVariables":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListPortfolioVariables(pid)
		return res, http.StatusBadRequest, err

	case "SavePortfolioVariable":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SavePortfolioVariableRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SavePortfolioVariable(req)
		return res, http.StatusBadRequest, err

	case "DeletePortfolioVariable":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeletePortfolioVariable(pid, id)

	case "ListPortfolioAssetClasses":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListPortfolioAssetClasses(pid)
		return res, http.StatusBadRequest, err

	case "SavePortfolioAssetClass":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SavePortfolioAssetClassRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SavePortfolioAssetClass(req)
		return res, http.StatusBadRequest, err

	case "DeletePortfolioAssetClass":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeletePortfolioAssetClass(pid, id)

	case "SavePortfolioEarmark":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SavePortfolioEarmarkRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SavePortfolioEarmark(req)
		return res, http.StatusBadRequest, err

	case "DeletePortfolioEarmark":
		if len(args) != 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		id, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		return nil, http.StatusBadRequest, app.DeletePortfolioEarmark(pid, id)

	case "ListPortfolioAccountPriorities":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.ListPortfolioAccountPriorities(pid)
		return res, http.StatusBadRequest, err

	case "SetPortfolioAccountPriorities":
		if len(args) != 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		req, err := decodeArg[vault.SetPortfolioAccountPrioritiesRequest](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		res, err := app.SetPortfolioAccountPriorities(req)
		return res, http.StatusBadRequest, err

	case "GetAggregatedAssets":
		if len(args) > 1 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 1, len(args))
		}
		baseCur := ""
		if len(args) == 1 {
			var err error
			baseCur, err = decodeArg[string](args, 0)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.GetAggregatedAssets(baseCur)
		return res, http.StatusBadRequest, err

	case "EvaluatePortfolio":
		if len(args) < 1 || len(args) > 2 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 2, len(args))
		}
		pid, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		newCash := ""
		if len(args) == 2 {
			newCash, err = decodeArg[string](args, 1)
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
		}
		res, err := app.EvaluatePortfolio(pid, newCash)
		return res, http.StatusBadRequest, err

	case "ListAllAccountsGlobal":
		if len(args) != 0 {
			return nil, http.StatusBadRequest, errInvalidArgs(method, 0, len(args))
		}
		res, err := app.ListAllAccountsGlobal()
		return res, http.StatusBadRequest, err

	default:
		return nil, http.StatusNotFound, fmt.Errorf("unknown RPC method %q", method)
	}
}
