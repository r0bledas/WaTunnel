package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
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

type ReqPacket struct {
	ID      string            `json:"id"`
	Kind    string            `json:"kind"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	BodyB64 string            `json:"body_b64"`
	Host    string            `json:"host"`
	Port    int               `json:"port"`
	ZeroRTT bool              `json:"zero_rtt"`
	Seq     int               `json:"seq"`
	B64     string            `json:"b64"`
	GzB64   string            `json:"gz_b64"`
	Items   []ReqPacket       `json:"items"`
}

type ResPacket struct {
	ID      string            `json:"id,omitempty"`
	Kind    string            `json:"kind,omitempty"`
	Status  int               `json:"status,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	BodyB64 string            `json:"body_b64,omitempty"`
	Error   string            `json:"error,omitempty"`
	OK      bool              `json:"ok,omitempty"`
	Seq     int               `json:"seq,omitempty"`
	B64     string            `json:"b64,omitempty"`
	Host    string            `json:"host,omitempty"`
	IPs     []string          `json:"ips,omitempty"`
	Items   []ResPacket       `json:"items,omitempty"`
}

var noisyDomains = []string{
	"datadoghq.com",
	"crashlytics.com",
	"app-measurement.com",
	"firebaselogging-pa.googleapis.com",
}

type tcpStream struct {
	id         string
	conn       net.Conn
	mu         sync.Mutex
	txSeq      int
	rxNext     int
	rxBuf      map[int][]byte
	closed     bool
	lastActive time.Time
}

func (s *tcpStream) writeOrdered(seq int, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.lastActive = time.Now()
	s.rxBuf[seq] = data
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
}

func (s *tcpStream) closeLocked() {
	if s.closed {
		return
	}
	s.closed = true
	_ = s.conn.Close()
}

func (s *tcpStream) close() {
	s.mu.Lock()
	s.closeLocked()
	s.mu.Unlock()
	tcpMu.Lock()
	delete(tcpStreams, s.id)
	tcpMu.Unlock()
}

var (
	waClient    *whatsmeow.Client
	targetJID   types.JID
	pairingCode string
	isConnected bool
	statusMu    sync.Mutex

	tcpStreams = map[string]*tcpStream{}
	tcpMu      sync.Mutex

	txQueue []ResPacket
	txSize  int
	txMu    sync.Mutex
	txWake  = make(chan struct{}, 1)

	seenKeys = map[string]struct{}{}
	seenMu   sync.Mutex
)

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

func gunzipBytes(raw []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	return io.ReadAll(gr)
}

func enqueueRes(rp ResPacket) {
	txMu.Lock()
	txQueue = append(txQueue, rp)
	txSize += len(rp.B64) + len(rp.BodyB64) + 64
	wake := txSize >= 48000
	txMu.Unlock()
	if wake {
		select {
		case txWake <- struct{}{}:
		default:
		}
	}
}

func startBatchFlusher() {
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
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

			sendBatch(items)
		}
	}()
}

func sendBatch(items []ResPacket) {
	if waClient == nil || !waClient.IsConnected() || targetJID.User == "" {
		return
	}
	var payload any
	if len(items) == 1 {
		payload = items[0]
	} else {
		payload = ResPacket{Kind: "batch", Items: items}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	gz, err := gzipBytes(raw)
	if err != nil {
		return
	}
	if len(gz) <= 22000 {
		env := map[string]string{
			"id":     "b",
			"gz_b64": base64.StdEncoding.EncodeToString(gz),
		}
		envRaw, _ := json.Marshal(env)
		msg := &waE2E.Message{Conversation: proto.String("!WTUN_RES:" + string(envRaw))}
		if _, err := waClient.SendMessage(context.Background(), targetJID, msg); err != nil {
			fmt.Printf("[ExitGo] SendMessage err: %v\n", err)
		}
	} else {
		up, err := waClient.Upload(context.Background(), gz, whatsmeow.MediaDocument)
		if err != nil {
			fmt.Printf("[ExitGo] Upload err: %v\n", err)
			return
		}
		msg := &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				Mimetype:      proto.String("application/gzip"),
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(up.FileLength),
				FileName:      proto.String("wtun_batch.bin.gz"),
				Caption:       proto.String("!WTUN_FILE:batch"),
			},
		}
		if _, err := waClient.SendMessage(context.Background(), targetJID, msg); err != nil {
			fmt.Printf("[ExitGo] SendDocument err: %v\n", err)
		}
	}
}

func handleTCPOpen(spec ReqPacket) {
	host := spec.Host
	port := spec.Port
	if port <= 0 {
		port = 443
	}
	for _, nd := range noisyDomains {
		if strings.HasSuffix(host, nd) {
			enqueueRes(ResPacket{ID: spec.ID, Kind: "tcp_close", Seq: 0})
			return
		}
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", host, port), 12*time.Second)
	if err != nil {
		fmt.Printf("[ExitGo] DIAL FAIL %s -> %s:%d: %v\n", spec.ID, host, port, err)
		if spec.ZeroRTT {
			enqueueRes(ResPacket{ID: spec.ID, Kind: "tcp_close", Seq: 0})
		} else {
			enqueueRes(ResPacket{ID: spec.ID, Kind: "tcp_open", OK: false, Error: err.Error()})
		}
		return
	}
	if spec.B64 != "" {
		if initData, err := base64.StdEncoding.DecodeString(spec.B64); err == nil && len(initData) > 0 {
			_, _ = conn.Write(initData)
		}
	}
	st := &tcpStream{
		id:         spec.ID,
		conn:       conn,
		rxBuf:      map[int][]byte{},
		lastActive: time.Now(),
	}
	tcpMu.Lock()
	if old, ok := tcpStreams[spec.ID]; ok {
		old.closeLocked()
	}
	for len(tcpStreams) >= 12 {
		var oldestID string
		var oldestT time.Time
		for k, v := range tcpStreams {
			if oldestID == "" || v.lastActive.Before(oldestT) {
				oldestID = k
				oldestT = v.lastActive
			}
		}
		if oldestID != "" {
			tcpStreams[oldestID].closeLocked()
			delete(tcpStreams, oldestID)
		} else {
			break
		}
	}
	tcpStreams[spec.ID] = st
	tcpMu.Unlock()

	fmt.Printf("[ExitGo] TCP OPEN(0RTT=%v) %s -> %s:%d\n", spec.ZeroRTT, spec.ID, host, port)
	if !spec.ZeroRTT {
		enqueueRes(ResPacket{ID: spec.ID, Kind: "tcp_open", OK: true})
	}

	go func() {
		defer func() {
			seq := st.txSeq
			st.txSeq++
			st.close()
			enqueueRes(ResPacket{ID: st.id, Kind: "tcp_close", Seq: seq})
		}()

		tmp := make([]byte, 32768)
		var buf bytes.Buffer
		for {
			if time.Since(st.lastActive) > 90*time.Second {
				return
			}
			win := 60 * time.Millisecond
			if st.txSeq > 0 {
				win = 120 * time.Millisecond
			}
			_ = conn.SetReadDeadline(time.Now().Add(win))
			n, rerr := conn.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
				st.lastActive = time.Now()
				if buf.Len() >= 48000 {
					seq := st.txSeq
					st.txSeq++
					enqueueRes(ResPacket{
						ID:   st.id,
						Kind: "tcp_data",
						Seq:  seq,
						B64:  base64.StdEncoding.EncodeToString(buf.Bytes()),
					})
					buf.Reset()
				}
			}
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					if buf.Len() > 0 {
						seq := st.txSeq
						st.txSeq++
						enqueueRes(ResPacket{
							ID:   st.id,
							Kind: "tcp_data",
							Seq:  seq,
							B64:  base64.StdEncoding.EncodeToString(buf.Bytes()),
						})
						buf.Reset()
					}
					continue
				}
				if buf.Len() > 0 {
					seq := st.txSeq
					st.txSeq++
					enqueueRes(ResPacket{
						ID:   st.id,
						Kind: "tcp_data",
						Seq:  seq,
						B64:  base64.StdEncoding.EncodeToString(buf.Bytes()),
					})
					buf.Reset()
				}
				return
			}
		}
	}()
}

func handleTCPData(spec ReqPacket) {
	raw, err := base64.StdEncoding.DecodeString(spec.B64)
	if err != nil {
		return
	}
	var st *tcpStream
	for i := 0; i < 30; i++ {
		tcpMu.Lock()
		st = tcpStreams[spec.ID]
		tcpMu.Unlock()
		if st != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st != nil {
		st.writeOrdered(spec.Seq, raw)
	}
}

func handleTCPClose(spec ReqPacket) {
	tcpMu.Lock()
	st := tcpStreams[spec.ID]
	tcpMu.Unlock()
	if st != nil {
		st.close()
	}
}

func handleHTTPReq(spec ReqPacket) {
	method := strings.ToUpper(spec.Method)
	if method == "" {
		method = "GET"
	}
	var bodyReader io.Reader
	if spec.BodyB64 != "" {
		if b, err := base64.StdEncoding.DecodeString(spec.BodyB64); err == nil && len(b) > 0 {
			bodyReader = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, spec.URL, bodyReader)
	if err != nil {
		enqueueRes(ResPacket{ID: spec.ID, Kind: "http", Status: 502, Error: err.Error()})
		return
	}
	for k, v := range spec.Headers {
		kl := strings.ToLower(k)
		if kl == "accept-encoding" || kl == "proxy-connection" || kl == "connection" || kl == "host" {
			continue
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept-Encoding", "identity")
	cli := &http.Client{Timeout: 20 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		enqueueRes(ResPacket{ID: spec.ID, Kind: "http", Status: 502, Error: err.Error()})
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	hdrs := map[string]string{}
	for k, vals := range resp.Header {
		if len(vals) > 0 && strings.ToLower(k) != "content-encoding" {
			hdrs[k] = vals[0]
		}
	}
	enqueueRes(ResPacket{
		ID:      spec.ID,
		Kind:    "http",
		Status:  resp.StatusCode,
		Headers: hdrs,
		BodyB64: base64.StdEncoding.EncodeToString(raw),
	})
}

func handleDNSReq(spec ReqPacket) {
	ips, err := net.LookupHost(spec.Host)
	rp := ResPacket{ID: spec.ID, Kind: "dns", Host: spec.Host, IPs: ips}
	if err != nil {
		rp.Error = err.Error()
	}
	enqueueRes(rp)
}

func dispatchReq(spec ReqPacket) {
	if spec.Kind == "batch" {
		if spec.GzB64 != "" {
			if raw, err := base64.StdEncoding.DecodeString(spec.GzB64); err == nil {
				if dec, err := gunzipBytes(raw); err == nil {
					var items []ReqPacket
					if err := json.Unmarshal(dec, &items); err == nil {
						for _, it := range items {
							dispatchReq(it)
						}
						return
					}
				}
			}
		}
		for _, it := range spec.Items {
			dispatchReq(it)
		}
		return
	}

	if spec.ID == "" {
		return
	}
	key := fmt.Sprintf("%s:%s:%d", spec.ID, spec.Kind, spec.Seq)
	seenMu.Lock()
	if _, dup := seenKeys[key]; dup {
		seenMu.Unlock()
		return
	}
	if len(seenKeys) > 3000 {
		seenKeys = map[string]struct{}{}
	}
	seenKeys[key] = struct{}{}
	seenMu.Unlock()

	switch spec.Kind {
	case "tcp_open":
		go handleTCPOpen(spec)
	case "tcp_data":
		go handleTCPData(spec)
	case "tcp_close":
		go handleTCPClose(spec)
	case "dns":
		go handleDNSReq(spec)
	default:
		go handleHTTPReq(spec)
	}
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

func handleEvent(evt any) {
	switch v := evt.(type) {
	case *events.Connected:
		if waClient != nil && waClient.Store.ID != nil {
			targetJID = waClient.Store.ID.ToNonAD()
			statusMu.Lock()
			isConnected = true
			pairingCode = ""
			statusMu.Unlock()
			fmt.Printf("[ExitGo] Connected to WhatsApp as %s (native WebSocket ~120ms)\n", targetJID.String())
		}
	case *events.Disconnected:
		statusMu.Lock()
		isConnected = false
		statusMu.Unlock()
		fmt.Println("[ExitGo] WhatsApp disconnected")
	case *events.Message:
		inner := unwrapMsg(v.Message)
		if inner == nil {
			return
		}
		txt := strings.TrimSpace(inner.GetConversation())
		if txt == "" {
			txt = strings.TrimSpace(inner.GetExtendedTextMessage().GetText())
		}
		if strings.HasPrefix(txt, "!WTUN_REQ:") {
			var spec ReqPacket
			if err := json.Unmarshal([]byte(strings.TrimSpace(txt[len("!WTUN_REQ:"):])), &spec); err == nil {
				dispatchReq(spec)
			}
		}
	}
}

func main() {
	dataDir := flag.String("data", ".", "Directory for watunnel_exit.db")
	pairPhone := flag.String("pair", "", "Phone number with country code for 8-digit pairing (e.g. 5218135537757)")
	statusPort := flag.Int("status-port", 5066, "Local HTTP status port")
	flag.Parse()

	_ = os.MkdirAll(*dataDir, 0o700)
	dbPath := filepath.Join(*dataDir, "watunnel_exit.db")
	container, err := sqlstore.New(context.Background(), "sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)", waLog.Noop)
	if err != nil {
		panic(err)
	}
	deviceStore, err := container.GetFirstDevice(context.Background())
	if err != nil {
		panic(err)
	}
	waClient = whatsmeow.NewClient(deviceStore, waLog.Noop)
	waClient.AddEventHandler(handleEvent)
	startBatchFlusher()

	// Local status server
	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
			statusMu.Lock()
			conn := isConnected
			pc := pairingCode
			statusMu.Unlock()
			tcpMu.Lock()
			active := len(tcpStreams)
			tcpMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"service":            "WaTunnel-ExitGo",
				"version":            "0.6.0",
				"connected":          conn,
				"jid":                targetJID.String(),
				"pairing_code":       pc,
				"active_tcp_streams": active,
			})
		})
		fmt.Printf("[ExitGo] Status endpoint on http://127.0.0.1:%d/status\n", *statusPort)
		_ = http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", *statusPort), mux)
	}()

	if waClient.Store.ID == nil {
		if *pairPhone != "" {
			if err := waClient.Connect(); err != nil {
				panic(err)
			}
			time.Sleep(1500 * time.Millisecond)
			code, err := waClient.PairPhone(context.Background(), *pairPhone, true, whatsmeow.PairClientChrome, "Chrome (Windows)")
			if err != nil {
				fmt.Printf("[ExitGo] PairPhone error: %v\n", err)
			} else {
				statusMu.Lock()
				pairingCode = code
				statusMu.Unlock()
				fmt.Printf("[ExitGo] PAIRING CODE: %s\n", code)
			}
		} else {
			qrChan, _ := waClient.GetQRChannel(context.Background())
			if err := waClient.Connect(); err != nil {
				panic(err)
			}
			go func() {
				for evt := range qrChan {
					if evt.Event == "code" {
						fmt.Printf("[ExitGo] QR: %s\n", evt.Code)
					}
				}
			}()
		}
	} else {
		if err := waClient.Connect(); err != nil {
			panic(err)
		}
	}

	select {}
}
