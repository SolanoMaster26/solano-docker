// Puente para que ytm-rs entre como INVITADO a una sala de BitChord.
//
//	ytm-rs  <->  este puente (127.0.0.1:8787)  <->  servidor BitChord  <->  celulares
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type obj = map[string]any

// ---------------------------------------------------------------- BitChord

type bcTrack struct {
	VideoID      string  `json:"videoId"`
	Title        string  `json:"title"`
	Artist       string  `json:"artist"`
	ThumbnailURL *string `json:"thumbnailUrl"`
	DurationMs   *int64  `json:"durationMs"`
	FromAutoplay bool    `json:"fromAutoplay"`
}

type bcPlayback struct {
	Seq        int      `json:"seq"`
	Track      *bcTrack `json:"track"`
	QueueSeq   int      `json:"queueSeq"`
	QueueIndex int      `json:"queueIndex"`
	IsPlaying  bool     `json:"isPlaying"`
	PositionMs int64    `json:"positionMs"`
	AnchorMs   int64    `json:"anchorMs"`
}

type bcQueue struct {
	Seq   int       `json:"seq"`
	Items []bcTrack `json:"items"`
}

type bcMember struct {
	MemberID    string `json:"memberId"`
	DisplayName string `json:"displayName"`
	IsHost      bool   `json:"isHost"`
}

type bcParty struct {
	HostOnlyControl bool        `json:"hostOnlyControl"`
	Members         []bcMember  `json:"members"`
	Playback        *bcPlayback `json:"playback"`
	Queue           *bcQueue    `json:"queue"`
}

type bcFrame struct {
	Type            string      `json:"type"`
	You             *bcMember   `json:"you"`
	Party           *bcParty    `json:"party"`
	Playback        *bcPlayback `json:"playback"`
	Queue           *bcQueue    `json:"queue"`
	Members         []bcMember  `json:"members"`
	HostOnlyControl bool        `json:"hostOnlyControl"`
	ClientMs        int64       `json:"clientMs"`
	ServerMs        int64       `json:"serverMs"`
	Error           string      `json:"error"`
	Message         string      `json:"message"`
	Reason          string      `json:"reason"`
}

// ---------------------------------------------------------------- ytm-rs

type ytArtist struct {
	Name string  `json:"name"`
	ID   *string `json:"id"`
}

type ytThumb struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type ytTrack struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Artists  []ytArtist `json:"artists"`
	Album    *ytArtist  `json:"album"`
	Duration *int64     `json:"duration"`
	Thumbs   []ytThumb  `json:"thumbs"`
}

type ytIn struct {
	T   string          `json:"t"`
	C   json.RawMessage `json:"c"`
	Cmd *struct {
		K     string   `json:"k"`
		Track *ytTrack `json:"track"`
		Pos   int64    `json:"pos"`
		Index int      `json:"index"`
	} `json:"cmd"`
}

// ytm-rs descarta TODO el estado si un ID no es un video de YouTube.
func validID(id string) bool {
	if len(id) != 11 {
		return false
	}
	for _, c := range id {
		if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func toYT(t bcTrack) ytTrack {
	out := ytTrack{ID: t.VideoID, Title: t.Title, Artists: []ytArtist{}, Thumbs: []ytThumb{}}
	if t.Artist != "" {
		out.Artists = append(out.Artists, ytArtist{Name: t.Artist})
	}
	if t.DurationMs != nil {
		secs := *t.DurationMs / 1000
		out.Duration = &secs
	}
	if t.ThumbnailURL != nil {
		// BitChord no manda el tamaño de la imagen.
		out.Thumbs = append(out.Thumbs, ytThumb{URL: *t.ThumbnailURL, Width: 544, Height: 544})
	}
	return out
}

func toBC(t ytTrack) bcTrack {
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		names = append(names, a.Name)
	}
	out := bcTrack{VideoID: t.ID, Title: t.Title, Artist: strings.Join(names, ", ")}
	if t.Duration != nil {
		ms := *t.Duration * 1000
		out.DurationMs = &ms
	}
	best := -1
	for _, th := range t.Thumbs {
		if th.Width > best {
			best = th.Width
			u := th.URL
			out.ThumbnailURL = &u
		}
	}
	return out
}

// ---------------------------------------------------------------- sesión

type session struct {
	yt, bc *websocket.Conn
	me     string

	pb      *bcPlayback
	queue   bcQueue
	members []bcMember
	control bool

	// Reloj: hora del servidor = hora local + offset.
	offset  int64
	samples []sample

	sentSig string
	origin  []int // índice en la cola enviada a ytm-rs -> índice en BitChord (-1: no existe)
	sent    []bcTrack
	pending *time.Timer // espera a que llegue el instante de anchorMs
}

type sample struct{ rtt, offset int64 }

func nowMs() int64 { return time.Now().UnixMilli() }

func (s *session) serverNow() int64 { return nowMs() + s.offset }

func write(c *websocket.Conn, v any) error {
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.WriteJSON(v)
}

func (s *session) pingBC() error {
	return write(s.bc, obj{"type": "ping", "clientMs": nowMs()})
}

// Se queda con la muestra de menor ida y vuelta entre las últimas 8.
func (s *session) onPong(t0, serverMs int64) {
	t1 := nowMs()
	s.samples = append(s.samples, sample{t1 - t0, serverMs - (t0+t1)/2})
	if len(s.samples) > 8 {
		s.samples = s.samples[1:]
	}
	best := s.samples[0]
	for _, x := range s.samples[1:] {
		if x.rtt < best.rtt {
			best = x
		}
	}
	s.offset = best.offset
}

func (s *session) setQueue(q *bcQueue) {
	if q != nil && q.Seq >= s.queue.Seq {
		s.queue = *q
	}
}

// Arma la cola que verá ytm-rs, garantizando que queue[index] sea la canción actual.
func (s *session) buildQueue() (list []ytTrack, index int, vid string) {
	list = []ytTrack{}
	s.origin, s.sent = nil, nil
	cur := s.pb.Track
	if cur == nil || !validID(cur.VideoID) {
		if cur != nil {
			log.Printf("canción actual %q no es un video de YouTube: ytm-rs se detiene", cur.VideoID)
		}
		return list, 0, ""
	}
	index = -1
	insertAt := 0
	for i, t := range s.queue.Items {
		if !validID(t.VideoID) {
			continue
		}
		if t.VideoID == cur.VideoID && (index < 0 || i == s.pb.QueueIndex) {
			index = len(list)
		}
		list = append(list, toYT(t))
		s.origin = append(s.origin, i)
		s.sent = append(s.sent, t)
		if i <= s.pb.QueueIndex {
			insertAt = len(list)
		}
	}
	if index < 0 {
		index = insertAt
		list = append(list[:index], append([]ytTrack{toYT(*cur)}, list[index:]...)...)
		s.origin = append(s.origin[:index], append([]int{-1}, s.origin[index:]...)...)
		s.sent = append(s.sent[:index], append([]bcTrack{*cur}, s.sent[index:]...)...)
	}
	return list, index, cur.VideoID
}

// Manda a ytm-rs un "state" si cambió algo importante, o un "tick" si no.
func (s *session) emit() error {
	if s.pending != nil {
		s.pending.Stop()
		s.pending = nil
	}
	p := s.pb
	if p == nil {
		return nil
	}
	if p.QueueSeq != s.queue.Seq {
		// Nuestra copia de la cola está atrasada.
		return write(s.bc, obj{"type": "syncQueue"})
	}
	now := s.serverNow()
	if p.IsPlaying && p.AnchorMs > now {
		// Arranque programado en el futuro: se envía cuando llegue.
		wait := p.AnchorMs - now
		if wait > 5000 {
			wait = 5000
		}
		s.pending = time.NewTimer(time.Duration(wait) * time.Millisecond)
		return nil
	}
	pos := p.PositionMs
	if p.IsPlaying && now > p.AnchorMs {
		pos += now - p.AnchorMs
	}
	vid, sig := "", ""
	if p.Track != nil {
		vid = p.Track.VideoID
		if d := p.Track.DurationMs; d != nil && *d > 0 && pos > *d {
			pos = *d
		}
	}
	if pos < 0 {
		pos = 0
	}
	sig = fmt.Sprint(p.QueueSeq, "|", p.QueueIndex, "|", vid, "|", p.IsPlaying)
	if sig == s.sentSig {
		if !validID(vid) {
			vid = ""
		}
		return write(s.yt, obj{"t": "tick", "vid": vid, "pos": pos, "playing": p.IsPlaying, "ts": now})
	}
	list, index, vid := s.buildQueue()
	s.sentSig = sig
	log.Printf("-> estado: video=%q posición=%dms sonando=%v cola=%d", vid, pos, p.IsPlaying && vid != "", len(list))
	return write(s.yt, obj{"t": "state", "queue": list, "index": index, "vid": vid,
		"pos": pos, "playing": p.IsPlaying && vid != "", "by": obj{}, "owner": obj{}, "ts": now})
}

// ytm-rs nunca debe creerse anfitrión: en ese modo ignora lo que le mandan.
func (s *session) roster() (host string, list []obj) {
	host = "bitchord"
	list = []obj{}
	for _, m := range s.members {
		list = append(list, obj{"id": m.MemberID, "name": m.DisplayName})
		if m.IsHost && m.MemberID != s.me {
			host = m.MemberID
		}
	}
	return
}

func (s *session) onBC(f bcFrame) error {
	switch f.Type {
	case "welcome":
		if f.You == nil || f.Party == nil {
			return fmt.Errorf("welcome incompleto")
		}
		s.me, s.members = f.You.MemberID, f.Party.Members
		s.control = !f.Party.HostOnlyControl
		s.offset = f.ServerMs - nowMs()
		s.pb = f.Party.Playback
		s.setQueue(f.Party.Queue)
		host, list := s.roster()
		if err := write(s.yt, obj{"t": "welcome", "you": s.me, "host": host, "control": s.control,
			"queue": s.control, "members": list, "state": nil, "tick": nil, "now": f.ServerMs}); err != nil {
			return err
		}
		return s.emit()
	case "pong":
		s.onPong(f.ClientMs, f.ServerMs)
	case "queue":
		s.setQueue(f.Queue)
		// El "state" suele venir justo después; si ya coincide, se envía ahora.
		if s.pb != nil && f.Queue != nil && s.pb.QueueSeq == f.Queue.Seq {
			return s.emit()
		}
	case "state":
		if f.Playback == nil || (s.pb != nil && f.Playback.Seq < s.pb.Seq) {
			return nil
		}
		s.pb = f.Playback
		return s.emit()
	case "members":
		s.members = f.Members
		host, list := s.roster()
		if err := write(s.yt, obj{"t": "members", "host": host, "members": list}); err != nil {
			return err
		}
		if s.control == f.HostOnlyControl {
			s.control = !f.HostOnlyControl
			return write(s.yt, obj{"t": "control", "on": s.control, "queue": s.control})
		}
	case "error":
		log.Printf("BitChord: %s: %s", f.Error, f.Message)
		code := "denied"
		if f.Error == "rate_limited" {
			code = "rate"
		}
		return write(s.yt, obj{"t": "error", "code": code, "msg": f.Message})
	case "bye":
		_ = write(s.yt, obj{"t": "error", "code": "bad", "msg": "BitChord te sacó de la sala (" + f.Reason + ")"})
		return fmt.Errorf("bye: %s", f.Reason)
	}
	return nil
}

// Convierte una petición de ytm-rs en un "control" de BitChord.
func (s *session) translate(in ytIn) obj {
	c := in.Cmd
	if c == nil {
		return nil
	}
	out := obj{"type": "control"}
	switch c.K {
	case "add", "next":
		if c.Track == nil || !validID(c.Track.ID) {
			return nil
		}
		out["action"], out["tracks"], out["playNext"] = "queueAdd", []bcTrack{toBC(*c.Track)}, c.K == "next"
	case "toggle":
		if s.pb == nil {
			return nil
		}
		out["action"] = "play"
		if s.pb.IsPlaying {
			out["action"] = "pause"
		}
	case "skip":
		out["action"] = "next"
	case "prev":
		out["action"] = "previous"
	case "seek":
		out["action"], out["positionMs"] = "seek", c.Pos
	case "jump":
		if c.Index < 0 || c.Index >= len(s.sent) || s.origin[c.Index] < 0 {
			return nil
		}
		out["action"], out["track"], out["queueIndex"] = "setTrack", s.sent[c.Index], s.origin[c.Index]
		out["positionMs"], out["isPlaying"] = 0, true
	default:
		return nil
	}
	return out
}

// ---------------------------------------------------------------- conexión

type bridge struct {
	server   *url.URL
	fixed    string // código real de BitChord, si se usa -codigo
	deviceID string
}

func (b *bridge) endpoint(ws bool, path string) string {
	u := *b.server
	if ws {
		u.Scheme = map[string]string{"http": "ws", "https": "wss"}[u.Scheme]
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	return u.String()
}

func (b *bridge) post(path, token string, body any) (int, []byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(http.MethodPost, b.endpoint(false, path), bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// Un servidor dormido (plan gratis) puede tardar en despertar.
	res, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, out, err
}

// Sin CheckOrigin propio, gorilla rechaza páginas web de otro origen;
// además rechazamos cualquier Origin porque ytm-rs no lo envía.
var upgrader = websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}

func refuse(c *websocket.Conn, code, msg string) {
	log.Printf("rechazado: %s", msg)
	_ = write(c, obj{"t": "error", "code": code, "msg": msg})
	_ = c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4000, code), time.Now().Add(time.Second))
}

type ytMsg struct {
	data []byte
	err  error
}

func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	code, ok := strings.CutPrefix(r.URL.Path, "/jam/")
	if !ok || code == "" || strings.Contains(code, "/") {
		http.NotFound(w, r)
		return
	}
	yt, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer yt.Close()
	yt.SetReadLimit(256 << 10)

	if r.URL.Query().Get("create") != "0" {
		refuse(yt, "bad", "El puente solo permite UNIRSE: crea la sala en BitChord")
		return
	}
	code = strings.ToUpper(code)
	if b.fixed != "" {
		code = b.fixed
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = "ytm-rs"
	}
	status, body, err := b.post("/api/parties/"+url.PathEscape(code)+"/join", "",
		obj{"userId": "puente-" + b.deviceID, "deviceId": b.deviceID, "displayName": name})
	if err != nil {
		log.Printf("no se pudo contactar el servidor: %v", err)
		return // ytm-rs reintenta solo
	}
	switch {
	case status == 404:
		refuse(yt, "not_found", "no existe esa sala")
		return
	case status == 409:
		refuse(yt, "full", "la sala está llena")
		return
	case status != 200:
		refuse(yt, "bad", fmt.Sprintf("el servidor respondió %d: %s", status, body))
		return
	}
	var joined struct{ Code, Token string }
	if err := json.Unmarshal(body, &joined); err != nil || joined.Token == "" {
		refuse(yt, "bad", "respuesta inesperada del servidor; ¿la URL es correcta?")
		return
	}
	path := url.PathEscape(joined.Code)
	bc, _, err := websocket.DefaultDialer.Dial(b.endpoint(true, "/ws/parties/"+path),
		http.Header{"Authorization": {"Bearer " + joined.Token}})
	if err != nil {
		log.Printf("falló el WebSocket con BitChord: %v", err)
		return
	}
	defer bc.Close()
	log.Printf("%s entró a la sala %s", name, joined.Code)

	done := make(chan struct{})
	defer close(done)
	fromYT := make(chan ytMsg)
	fromBC := make(chan ytMsg)
	read := func(c *websocket.Conn, ch chan ytMsg, idle time.Duration) {
		for {
			_ = c.SetReadDeadline(time.Now().Add(idle))
			_, data, err := c.ReadMessage()
			select {
			case ch <- ytMsg{data, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}
	go read(yt, fromYT, 90*time.Second)
	go read(bc, fromBC, 30*time.Second)

	s := &session{yt: yt, bc: bc}
	// 5 mediciones rápidas y luego una cada 10 s (también evita el cierre por inactividad).
	ping := time.NewTicker(300 * time.Millisecond)
	defer ping.Stop()
	pings := 0

	for {
		var wake <-chan time.Time
		if s.pending != nil {
			wake = s.pending.C
		}
		select {
		case <-ping.C:
			if pings++; pings == 5 {
				ping.Reset(10 * time.Second)
			}
			err = s.pingBC()
		case <-wake:
			s.pending = nil
			err = s.emit()
		case m := <-fromBC:
			if m.err != nil {
				log.Printf("se cortó BitChord: %v", m.err)
				return // sin "ended": ytm-rs se reconecta
			}
			var f bcFrame
			if e := json.Unmarshal(m.data, &f); e != nil {
				log.Printf("mensaje ilegible de BitChord: %v", e)
				continue
			}
			err = s.onBC(f)
		case m := <-fromYT:
			if m.err != nil {
				log.Printf("ytm-rs se desconectó")
				return // BitChord guarda el lugar un rato
			}
			if string(m.data) == "ping" {
				err = yt.WriteMessage(websocket.TextMessage, []byte("pong"))
				break
			}
			var in ytIn
			if json.Unmarshal(m.data, &in) != nil {
				continue
			}
			switch in.T {
			case "ping":
				err = write(yt, obj{"t": "pong", "c": in.C, "s": s.serverNow()})
			case "req":
				if out := s.translate(in); out != nil {
					log.Printf("<- petición: %s", in.Cmd.K)
					err = write(bc, out)
				}
			case "bye":
				if _, _, e := b.post("/api/parties/"+path+"/leave", joined.Token, obj{}); e != nil {
					log.Printf("no se pudo avisar la salida: %v", e)
				}
				log.Printf("%s salió de la sala", name)
				return
			}
		}
		if err != nil {
			log.Printf("conexión cerrada: %v", err)
			return
		}
	}
}

func main() {
	server := flag.String("server", "", "URL de tu servidor BitChord, p. ej. https://mi-jam.fly.dev")
	listen := flag.String("listen", "127.0.0.1:8787", "dirección local del puente")
	fixed := flag.String("codigo", "", "código real de la sala (úsalo si tiene 0 o 1)")
	flag.Parse()

	u, err := url.Parse(strings.TrimRight(*server, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		log.Fatal(`falta -server con una URL válida, p. ej. -server https://mi-jam.fly.dev`)
	}
	id := make([]byte, 12)
	if _, err := rand.Read(id); err != nil {
		log.Fatal(err)
	}
	b := &bridge{server: u, fixed: strings.ToUpper(strings.TrimSpace(*fixed)), deviceID: hex.EncodeToString(id)}
	log.Printf("puente en ws://%s -> %s", *listen, u)
	srv := &http.Server{Addr: *listen, Handler: b, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
