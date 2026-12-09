package watunnelcore

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

type Callback interface {
	OnQR(code string)
	OnStatus(connected bool, jid string)
	OnLog(line string)
}

type TunnelResponse struct {
	ID      string            `json:"id"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	BodyB64 string            `json:"body_b64"`
	Error   string            `json:"error"`
}

var (
	mu        sync.Mutex
	client    *whatsmeow.Client
	httpSrv   *http.Server
	targetJID types.JID
	cbRef     Callback
	pending   = map[string]chan TunnelResponse{}
	pendMu    sync.Mutex
)

func logf(format string, args ...any) {
	if cbRef != nil {
		cbRef.OnLog(fmt.Sprintf(format, args...))
	}
}

func randID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func unwrapMsg(m *waE2E.Message) *waE2E.Message {
	cur := m
	for i := 0; i < 4 && cur != nil; i++ {
		if cur.GetEphemeralMessage().GetMessage() != nil {
			cur = cur.GetEphemeralMessage().GetMessage()
		} else if cur.GetDocumentWithCaptionMessage().GetMessage() != nil {
			cur = cur.GetDocumentWithCaptionMessage().GetMessage()
		} else if cur.GetViewOnceMessage().GetMessage() != nil {
			cur = cur.GetViewOnceMessage().GetMessage()
		} else {
			break
		}
	}
	return cur
}

func gunzipJSON(raw []byte) (TunnelResponse, error) {
	var tr TunnelResponse
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return tr, err
	}
	defer gr.Close()
	dec, err := io.ReadAll(gr)
	if err != nil {
		return tr, err
	}
	err = json.Unmarshal(dec, &tr)
	return tr, err
}

func deliverResponse(tr TunnelResponse) {
	pendMu.Lock()
	ch, ok := pending[tr.ID]
	if ok {
		delete(pending, tr.ID)
	}
	pendMu.Unlock()
	if ok {
		select {
		case ch <- tr:
		default:
		}
	}
}

func handleEvent(evt any) {
	switch v := evt.(type) {
	case *events.Connected:
		if client != nil && client.Store.ID != nil {
			targetJID = client.Store.ID.ToNonAD()
			logf("Connected to WhatsApp as %s", targetJID.String())
			if cbRef != nil {
				cbRef.OnStatus(true, targetJID.String())
			}
		}
	case *events.Disconnected:
		logf("WhatsApp disconnected")
		if cbRef != nil {
			cbRef.OnStatus(false, "")
		}
	case *events.Message:
		inner := unwrapMsg(v.Message)
		if inner == nil {
			return
		}
		if doc := inner.GetDocumentMessage(); doc != nil {
			cap := strings.TrimSpace(doc.GetCaption())
			if strings.HasPrefix(cap, "!WTUN_FILE:") {
				go func() {
					data, err := client.Download(context.Background(), doc)
					if err != nil {
						logf("File download error: %v", err)
						return
					}
					tr, err := gunzipJSON(data)
					if err != nil {
						logf("File gunzip error: %v", err)
						return
					}
					logf("Received !WTUN_FILE id=%s (%d bytes)", tr.ID, len(data))
					deliverResponse(tr)
				}()
				return
			}
		}
		txt := strings.TrimSpace(inner.GetConversation())
		if txt == "" {
			txt = strings.TrimSpace(inner.GetExtendedTextMessage().GetText())
		}
		if strings.HasPrefix(txt, "!WTUN_RES:") {
			var env struct {
				ID    string `json:"id"`
				GzB64 string `json:"gz_b64"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(txt[len("!WTUN_RES:"):])), &env); err == nil {
				if raw, err := base64.StdEncoding.DecodeString(env.GzB64); err == nil {
					if tr, err := gunzipJSON(raw); err == nil {
						logf("Received !WTUN_RES id=%s (status=%d)", tr.ID, tr.Status)
						deliverResponse(tr)
					}
				}
			}
		}
	}
}

func sendTunnelHTTP(method, targetURL string, headers map[string]string, body []byte) (TunnelResponse, error) {
	if client == nil || !client.IsConnected() || targetJID.User == "" {
		return TunnelResponse{}, fmt.Errorf("WhatsApp not connected")
	}
	id := randID()
	ch := make(chan TunnelResponse, 1)
	pendMu.Lock()
	pending[id] = ch
	pendMu.Unlock()

	spec := map[string]any{
		"id":       id,
		"kind":     "http",
		"method":   method,
		"url":      targetURL,
		"headers":  headers,
		"body_b64": base64.StdEncoding.EncodeToString(body),
	}
	rawSpec, _ := json.Marshal(spec)
	msg := &waE2E.Message{Conversation: proto.String("!WTUN_REQ:" + string(rawSpec))}
	logf("TX !WTUN_REQ id=%s %s %s", id, method, targetURL)
	if _, err := client.SendMessage(context.Background(), targetJID, msg); err != nil {
		pendMu.Lock()
		delete(pending, id)
		pendMu.Unlock()
		return TunnelResponse{}, err
	}

	select {
	case tr := <-ch:
		return tr, nil
	case <-time.After(45 * time.Second):
		pendMu.Lock()
		delete(pending, id)
		pendMu.Unlock()
		return TunnelResponse{}, fmt.Errorf("timeout waiting for exit node")
	}
}

func startLocalProxy() {
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			http.Error(w, "HTTPS CONNECT tunneling coming in v0.3; use HTTP URLs for now", http.StatusNotImplemented)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 512*1024))
		hdrs := map[string]string{}
		for k, vals := range r.Header {
			if len(vals) > 0 {
				hdrs[k] = vals[0]
			}
		}
		tr, err := sendTunnelHTTP(r.Method, r.URL.String(), hdrs, body)
		if err != nil {
			http.Error(w, "WaTunnel error: "+err.Error(), http.StatusBadGateway)
			return
		}
		if ct, ok := tr.Headers["Content-Type"]; ok && ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		status := tr.Status
		if status == 0 {
			status = 200
		}
		w.WriteHeader(status)
		if tr.BodyB64 != "" {
			if raw, err := base64.StdEncoding.DecodeString(tr.BodyB64); err == nil {
				_, _ = w.Write(raw)
			}
		}
	})
	httpSrv = &http.Server{Addr: "127.0.0.1:8080", Handler: mux}
	go func() {
		logf("Local proxy listening on http://127.0.0.1:8080")
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logf("Proxy error: %v", err)
		}
	}()
}

func Start(dataDir string, cb Callback) error {
	mu.Lock()
	defer mu.Unlock()
	cbRef = cb
	if client != nil {
		return nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	dbPath := filepath.Join(dataDir, "watunnel.db")
	container, err := sqlstore.New(context.Background(), "sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)", waLog.Noop)
	if err != nil {
		return err
	}
	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		return err
	}
	client = whatsmeow.NewClient(deviceStore, waLog.Noop)
	client.AddEventHandler(handleEvent)
	startLocalProxy()

	if client.Store.ID == nil {
		qrChan, err := client.GetQRChannel(context.Background())
		if err != nil {
			return err
		}
		if err := client.Connect(); err != nil {
			return err
		}
		go func() {
			for evt := range qrChan {
				if evt.Event == "code" {
					logf("QR ready - scan with iPhone WhatsApp -> Linked Devices")
					if cbRef != nil {
						cbRef.OnQR(evt.Code)
					}
				}
			}
		}()
	} else {
		if err := client.Connect(); err != nil {
			return err
		}
	}
	return nil
}

func TestFetch(targetURL string) string {
	tr, err := sendTunnelHTTP("GET", targetURL, map[string]string{"User-Agent": "WaTunnel/0.2"}, nil)
	if err != nil {
		return "Error: " + err.Error()
	}
	raw, _ := base64.StdEncoding.DecodeString(tr.BodyB64)
	preview := string(raw)
	if len(preview) > 220 {
		preview = preview[:220] + "..."
	}
	return fmt.Sprintf("HTTP %d (%d bytes): %s", tr.Status, len(raw), preview)
}

func Stop() {
	mu.Lock()
	defer mu.Unlock()
	if httpSrv != nil {
		_ = httpSrv.Close()
		httpSrv = nil
	}
	if client != nil {
		client.Disconnect()
		client = nil
	}
}

func ResetAuth(dataDir string) {
	Stop()
	_ = os.Remove(filepath.Join(dataDir, "watunnel.db"))
	logf("WhatsApp auth cleared.")
}
