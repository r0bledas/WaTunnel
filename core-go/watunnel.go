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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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

type TunnelPacket struct {
	ID      string            `json:"id"`
	Kind    string            `json:"kind"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	BodyB64 string            `json:"body_b64"`
	Error   string            `json:"error"`
	OK      bool              `json:"ok"`
	Seq     int               `json:"seq"`
	B64     string            `json:"b64"`
	Items   []TunnelPacket    `json:"items"`
}

type tcpStream struct {
	id      string
	conn    net.Conn
	openCh  chan TunnelPacket
	mu      sync.Mutex
	rxNext  int
	rxBuf   map[int][]byte
	closeAt int
	closed  bool
}

func (s *tcpStream) attachConn(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = c
	s.flushLocked()
}

func (s *tcpStream) onData(seq int, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.rxBuf[seq] = data
	s.flushLocked()
}

func (s *tcpStream) onRemoteClose(seq int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeAt = seq
	s.flushLocked()
}

func (s *tcpStream) flushLocked() {
	if s.conn == nil || s.closed {
		return
	}
	for {
		chunk, ok := s.rxBuf[s.rxNext]
		if !ok {
			break
		}
		delete(s.rxBuf, s.rxNext)
		s.rxNext++
		if len(chunk) > 0 {
			if _, err := s.conn.Write(chunk); err != nil {
				s.closeLocked()
				return
			}
		}
	}
	if s.closeAt >= 0 && s.rxNext >= s.closeAt {
		s.closeLocked()
	}
}

func (s *tcpStream) closeLocked() {
	if s.closed {
		return
	}
	s.closed = true
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

func (s *tcpStream) close() {
	s.mu.Lock()
	s.closeLocked()
	s.mu.Unlock()
}

var (
	mu         sync.Mutex
	sendMu     sync.Mutex
	client     *whatsmeow.Client
	httpSrv    *http.Server
	targetJID  types.JID
	cbRef      Callback
	pending    = map[string]chan TunnelPacket{}
	pendMu     sync.Mutex
	tcpStreams = map[string]*tcpStream{}
	tcpMu      sync.Mutex
	tcpSem     = make(chan struct{}, 8)

	txQueue     []map[string]any
	txSize      int
	txMu        sync.Mutex
	txWake      = make(chan struct{}, 1)
	flusherOnce sync.Once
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

func gunzipPacket(raw []byte) (TunnelPacket, error) {
	var tp TunnelPacket
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return tp, err
	}
	defer gr.Close()
	dec, err := io.ReadAll(gr)
	if err != nil {
		return tp, err
	}
	err = json.Unmarshal(dec, &tp)
	return tp, err
}

func gzipBytes(raw []byte) ([]byte, error) {
	var b bytes.Buffer
	gw, err := gzip.NewWriterLevel(&b, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gw.Write(raw); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func startTxFlusher() {
	flusherOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(90 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
				case <-txWake:
				}
				txMu.Lock()
				if len(txQueue) == 0 {
					txMu.Unlock()
					continue
				}
				items := txQueue
				txQueue = nil
				txSize = 0
				txMu.Unlock()

				if len(items) == 1 {
					_ = sendReqJSONDirect(items[0])
					continue
				}
				raw, err := json.Marshal(items)
				if err != nil {
					continue
				}
				gz, err := gzipBytes(raw)
				if err != nil {
					continue
				}
				_ = sendReqJSONDirect(map[string]any{
					"kind":   "batch",
					"gz_b64": base64.StdEncoding.EncodeToString(gz),
				})
			}
		}()
	})
}

func sendReqJSONDirect(spec map[string]any) error {
	if client == nil || !client.IsConnected() || targetJID.User == "" {
		return fmt.Errorf("WhatsApp not connected")
	}
	rawSpec, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	msg := &waE2E.Message{Conversation: proto.String("!WTUN_REQ:" + string(rawSpec))}
	sendMu.Lock()
	defer sendMu.Unlock()
	_, err = client.SendMessage(context.Background(), targetJID, msg)
	return err
}

func sendReqJSON(spec map[string]any) error {
	if client == nil || !client.IsConnected() || targetJID.User == "" {
		return fmt.Errorf("WhatsApp not connected")
	}
	startTxFlusher()
	est := 96
	if s, ok := spec["b64"].(string); ok {
		est += len(s)
	}
	if s, ok := spec["body_b64"].(string); ok {
		est += len(s)
	}
	txMu.Lock()
	txQueue = append(txQueue, spec)
	txSize += est
	wake := txSize >= 24000
	txMu.Unlock()
	if wake {
		select {
		case txWake <- struct{}{}:
		default:
		}
	}
	return nil
}

func deliverPacket(tp TunnelPacket) {
	if tp.Kind == "batch" {
		for _, item := range tp.Items {
			deliverPacket(item)
		}
		return
	}
	switch tp.Kind {
	case "tcp_open":
		tcpMu.Lock()
		st := tcpStreams[tp.ID]
		tcpMu.Unlock()
		if st != nil {
			select {
			case st.openCh <- tp:
			default:
			}
		}
		return
	case "tcp_data":
		tcpMu.Lock()
		st := tcpStreams[tp.ID]
		tcpMu.Unlock()
		if st != nil {
			raw, err := base64.StdEncoding.DecodeString(tp.B64)
			if err == nil {
				st.onData(tp.Seq, raw)
			}
		}
		return
	case "tcp_close":
		tcpMu.Lock()
		st := tcpStreams[tp.ID]
		tcpMu.Unlock()
		if st != nil {
			st.onRemoteClose(tp.Seq)
		}
		return
	}

	pendMu.Lock()
	ch, ok := pending[tp.ID]
	if ok {
		delete(pending, tp.ID)
	}
	pendMu.Unlock()
	if ok {
		select {
		case ch <- tp:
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
					tp, err := gunzipPacket(data)
					if err != nil {
						logf("File gunzip error: %v", err)
						return
					}
					deliverPacket(tp)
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
					if tp, err := gunzipPacket(raw); err == nil {
						deliverPacket(tp)
					}
				}
			}
		}
	}
}

func sendTunnelHTTP(method, targetURL string, headers map[string]string, body []byte) (TunnelPacket, error) {
	id := randID()
	ch := make(chan TunnelPacket, 1)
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
	logf("TX HTTP id=%s %s %s", id, method, targetURL)
	if err := sendReqJSON(spec); err != nil {
		pendMu.Lock()
		delete(pending, id)
		pendMu.Unlock()
		return TunnelPacket{}, err
	}

	select {
	case tp := <-ch:
		return tp, nil
	case <-time.After(45 * time.Second):
		pendMu.Lock()
		delete(pending, id)
		pendMu.Unlock()
		return TunnelPacket{}, fmt.Errorf("timeout waiting for exit node")
	}
}

func handleConnect(w http.ResponseWriter, r *http.Request) {
	select {
	case tcpSem <- struct{}{}:
	default:
		http.Error(w, "WaTunnel busy (max 6 concurrent streams)", http.StatusServiceUnavailable)
		return
	}

	host, portStr, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
		portStr = "443"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		port = 443
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		<-tcpSem
		http.Error(w, "Hijacking not supported", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		<-tcpSem
		return
	}
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = conn.Close()
		<-tcpSem
		return
	}

	sid := randID()
	st := &tcpStream{
		id:      sid,
		conn:    conn,
		openCh:  make(chan TunnelPacket, 1),
		rxBuf:   map[int][]byte{},
		closeAt: -1,
	}
	tcpMu.Lock()
	tcpStreams[sid] = st
	tcpMu.Unlock()

	var releaseOnce sync.Once
	cleanup := func() {
		st.close()
		tcpMu.Lock()
		delete(tcpStreams, sid)
		tcpMu.Unlock()
		releaseOnce.Do(func() { <-tcpSem })
	}

	// Zero-RTT: grab initial TLS ClientHello and combine it with tcp_open into ONE WhatsApp packet
	go func() {
		defer func() {
			_ = sendReqJSON(map[string]any{"id": sid, "kind": "tcp_close", "seq": 0})
			cleanup()
		}()

		var initBuf bytes.Buffer
		if n := rw.Reader.Buffered(); n > 0 {
			pre := make([]byte, n)
			if k, _ := io.ReadFull(rw.Reader, pre); k > 0 {
				initBuf.Write(pre[:k])
			}
		}
		if initBuf.Len() == 0 {
			tmp0 := make([]byte, 16384)
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, _ := conn.Read(tmp0)
			if n > 0 {
				initBuf.Write(tmp0[:n])
			}
		}

		logf("TX 0RTT %s -> %s:%d (%dB)", sid, host, port, initBuf.Len())
		if err := sendReqJSON(map[string]any{
			"id":       sid,
			"kind":     "tcp_open",
			"host":     host,
			"port":     port,
			"zero_rtt": true,
			"b64":      base64.StdEncoding.EncodeToString(initBuf.Bytes()),
		}); err != nil {
			return
		}

		txSeq := 0
		flushChunk := func(data []byte) bool {
			if len(data) == 0 {
				return true
			}
			err := sendReqJSON(map[string]any{
				"id":   sid,
				"kind": "tcp_data",
				"seq":  txSeq,
				"b64":  base64.StdEncoding.EncodeToString(data),
			})
			txSeq++
			return err == nil
		}

		tmp := make([]byte, 16384)
		var batch bytes.Buffer
		for {
			_ = conn.SetReadDeadline(time.Now().Add(120 * time.Millisecond))
			n, rerr := conn.Read(tmp)
			if n > 0 {
				batch.Write(tmp[:n])
				if batch.Len() >= 24576 {
					if !flushChunk(batch.Bytes()) {
						return
					}
					batch.Reset()
				}
			}
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					if batch.Len() > 0 {
						if !flushChunk(batch.Bytes()) {
							return
						}
						batch.Reset()
					}
					continue
				}
				if batch.Len() > 0 {
					_ = flushChunk(batch.Bytes())
				}
				return
			}
		}
	}()
}

func startLocalProxy() {
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			handleConnect(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 512*1024))
		hdrs := map[string]string{}
		for k, vals := range r.Header {
			if len(vals) > 0 {
				hdrs[k] = vals[0]
			}
		}
		tp, err := sendTunnelHTTP(r.Method, r.URL.String(), hdrs, body)
		if err != nil {
			http.Error(w, "WaTunnel error: "+err.Error(), http.StatusBadGateway)
			return
		}
		if ct, ok := tp.Headers["Content-Type"]; ok && ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		status := tp.Status
		if status == 0 {
			status = 200
		}
		w.WriteHeader(status)
		if tp.BodyB64 != "" {
			if raw, err := base64.StdEncoding.DecodeString(tp.BodyB64); err == nil {
				_, _ = w.Write(raw)
			}
		}
	})
	httpSrv = &http.Server{Addr: "127.0.0.1:8080", Handler: mux}
	go func() {
		logf("Local HTTP/HTTPS proxy listening on 127.0.0.1:8080")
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

func PairPhone(phone string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("engine not started")
	}
	code, err := client.PairPhone(context.Background(), phone, true, whatsmeow.PairClientSafari, "Safari (iOS)")
	if err != nil {
		return "", err
	}
	logf("Pairing code ready: %s (paste into WhatsApp -> Linked Devices)", code)
	return code, nil
}

func CheckUpdate(currentVer string) string {
	tp, err := sendTunnelHTTP(
		"GET",
		"https://api.github.com/repos/r0bledas/WaTunnel/releases/latest",
		map[string]string{
			"User-Agent": "WaTunnel/" + currentVer,
			"Accept":     "application/vnd.github+json",
		},
		nil,
	)
	if err != nil {
		return "ERROR|" + err.Error()
	}
	raw, err := base64.StdEncoding.DecodeString(tp.BodyB64)
	if err != nil {
		return "ERROR|invalid response"
	}
	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(raw, &rel); err != nil || rel.TagName == "" {
		return "ERROR|parse failed"
	}
	apkURL := rel.HTMLURL
	for _, a := range rel.Assets {
		if strings.HasSuffix(strings.ToLower(a.Name), ".apk") {
			apkURL = a.BrowserDownloadURL
			break
		}
	}
	if strings.TrimPrefix(rel.TagName, "v") == strings.TrimPrefix(currentVer, "v") {
		return "UP_TO_DATE|" + rel.TagName
	}
	return "UPDATE|" + rel.TagName + "|" + apkURL
}

func TestFetch(targetURL string) string {
	tp, err := sendTunnelHTTP("GET", targetURL, map[string]string{"User-Agent": "WaTunnel/0.3"}, nil)
	if err != nil {
		return "Error: " + err.Error()
	}
	raw, _ := base64.StdEncoding.DecodeString(tp.BodyB64)
	preview := string(raw)
	if len(preview) > 220 {
		preview = preview[:220] + "..."
	}
	return fmt.Sprintf("HTTP %d (%d bytes): %s", tp.Status, len(raw), preview)
}

func Stop() {
	mu.Lock()
	defer mu.Unlock()
	if httpSrv != nil {
		_ = httpSrv.Close()
		httpSrv = nil
	}
	tcpMu.Lock()
	for id, st := range tcpStreams {
		st.close()
		delete(tcpStreams, id)
	}
	tcpMu.Unlock()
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
