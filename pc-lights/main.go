// PC Lights Remote: a tiny web server that runs on the PC and lets a phone on
// the same Wi-Fi control the PC's RGB lighting through OpenRGB.
package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

type Hub struct {
	mu      sync.Mutex
	addr    string
	client  *Client
	devices []Device
	loaded  time.Time
	lastErr string
}

// ensure connects and loads the device list if needed. Caller holds mu.
func (h *Hub) ensure(maxAge time.Duration) error {
	if h.client == nil {
		c, err := Dial(h.addr)
		if err != nil {
			return err
		}
		h.client = c
		h.devices = nil
	}
	if h.devices == nil || h.client.dirty || time.Since(h.loaded) > maxAge {
		devs, err := h.client.Devices()
		if err != nil {
			h.drop()
			return err
		}
		h.devices = devs
		h.loaded = time.Now()
	}
	return nil
}

func (h *Hub) drop() {
	if h.client != nil {
		h.client.Close()
	}
	h.client = nil
	h.devices = nil
}

// do runs fn with a live connection, reconnecting once if the link had died.
func (h *Hub) do(fn func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if err = h.ensure(time.Hour); err == nil {
			if err = fn(); err == nil {
				h.lastErr = ""
				return nil
			}
			var ue userError
			if errors.As(err, &ue) {
				return err
			}
			h.drop()
		}
	}
	h.lastErr = err.Error()
	return err
}

type userError struct{ msg string }

func (e userError) Error() string { return e.msg }

func lerp(lo, hi uint32, pct int) uint32 {
	pct = max(0, min(100, pct))
	return uint32(int64(lo) + (int64(hi)-int64(lo))*int64(pct)/100)
}

func unlerp(lo, hi, v uint32) int {
	if lo == hi {
		return 100
	}
	return max(0, min(100, int((int64(v)-int64(lo))*100/(int64(hi)-int64(lo)))))
}

// setMode switches a device to a mode, optionally changing speed/brightness/colour.
func (h *Hub) setMode(dev, idx int, col *Color, speed, bright *int) error {
	if dev < 0 || dev >= len(h.devices) {
		return userError{"no such device"}
	}
	d := &h.devices[dev]
	if idx < 0 || idx >= len(d.Modes) {
		return userError{"no such mode"}
	}
	m := d.Modes[idx]
	if m.Flags&flagHasSpeed != 0 && speed != nil {
		m.Speed = lerp(m.SpeedMin, m.SpeedMax, *speed)
	}
	if m.Flags&flagHasBrightness != 0 && bright != nil {
		m.Brightness = lerp(m.BrightnessMin, m.BrightnessMax, *bright)
	}
	if m.ColorMode == colorModeSpecific && col != nil {
		n := max(len(m.Colors), int(m.ColorsMin), 1)
		if m.ColorsMax > 0 {
			n = min(n, int(m.ColorsMax))
		}
		m.Colors = make([]Color, n)
		for i := range m.Colors {
			m.Colors[i] = *col
		}
	}
	if err := h.client.UpdateMode(dev, idx, m); err != nil {
		return err
	}
	d.Modes[idx] = m
	d.ActiveMode = idx
	if m.ColorMode == colorModePerLED && col != nil && d.NumLEDs > 0 {
		return h.client.UpdateLEDs(dev, *col, d.NumLEDs)
	}
	return nil
}

// solidMode picks the mode best suited to showing one plain colour.
func solidMode(d *Device) int {
	for _, want := range []string{"direct", "static"} {
		for i, m := range d.Modes {
			if strings.EqualFold(m.Name, want) {
				return i
			}
		}
	}
	for i, m := range d.Modes {
		if m.ColorMode == colorModePerLED {
			return i
		}
	}
	for i, m := range d.Modes {
		if m.ColorMode == colorModeSpecific {
			return i
		}
	}
	return d.ActiveMode
}

func (h *Hub) solid(dev int, col Color) error {
	full := 100
	targets := []int{dev}
	if dev < 0 {
		targets = targets[:0]
		for i := range h.devices {
			targets = append(targets, i)
		}
	}
	for _, i := range targets {
		if i >= len(h.devices) {
			return userError{"no such device"}
		}
		if len(h.devices[i].Modes) == 0 {
			continue
		}
		if err := h.setMode(i, solidMode(&h.devices[i]), &col, nil, &full); err != nil {
			return err
		}
	}
	return nil
}

func parseColor(s string, brightness int) (Color, error) {
	s = strings.TrimPrefix(s, "#")
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil || len(s) != 6 {
		return Color{}, userError{"bad colour"}
	}
	b := uint64(max(0, min(100, brightness)))
	return Color{uint8((v >> 16 & 255) * b / 100), uint8((v >> 8 & 255) * b / 100), uint8((v & 255) * b / 100)}, nil
}

// ---- HTTP ----

type modeJSON struct {
	Name          string `json:"name"`
	HasSpeed      bool   `json:"hasSpeed"`
	HasBrightness bool   `json:"hasBrightness"`
	HasColor      bool   `json:"hasColor"`
	Speed         int    `json:"speed"`
	Brightness    int    `json:"brightness"`
}
type deviceJSON struct {
	ID     int        `json:"id"`
	Name   string     `json:"name"`
	Vendor string     `json:"vendor"`
	LEDs   int        `json:"leds"`
	Active int        `json:"active"`
	Modes  []modeJSON `json:"modes"`
}
type stateJSON struct {
	Connected bool         `json:"connected"`
	Error     string       `json:"error,omitempty"`
	Devices   []deviceJSON `json:"devices"`
}

func (h *Hub) state() stateJSON {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := stateJSON{Devices: []deviceJSON{}}
	if err := h.ensure(10 * time.Second); err != nil {
		st.Error = err.Error()
		return st
	}
	st.Connected = true
	for i, d := range h.devices {
		dj := deviceJSON{ID: i, Name: d.Name, Vendor: d.Vendor, LEDs: d.NumLEDs, Active: d.ActiveMode, Modes: []modeJSON{}}
		for _, m := range d.Modes {
			dj.Modes = append(dj.Modes, modeJSON{
				Name:          m.Name,
				HasSpeed:      m.Flags&flagHasSpeed != 0,
				HasBrightness: m.Flags&flagHasBrightness != 0,
				HasColor:      m.ColorMode == colorModePerLED || m.ColorMode == colorModeSpecific,
				Speed:         unlerp(m.SpeedMin, m.SpeedMax, m.Speed),
				Brightness:    unlerp(m.BrightnessMin, m.BrightnessMax, m.Brightness),
			})
		}
		st.Devices = append(st.Devices, dj)
	}
	return st
}

type request struct {
	Device     int    `json:"device"`
	Mode       int    `json:"mode"`
	Color      string `json:"color"`
	Brightness *int   `json:"brightness"`
	Speed      *int   `json:"speed"`
}

func (h *Hub) handle(fn func(req request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		// Browsers cannot send JSON cross-site without a preflight, which we
		// never approve, so other websites cannot drive the lights.
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "JSON only", http.StatusUnsupportedMediaType)
			return
		}
		var req request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := h.do(func() error { return fn(req) }); err != nil {
			code := http.StatusBadGateway
			var ue userError
			if errors.As(err, &ue) {
				code = http.StatusBadRequest
			}
			http.Error(w, err.Error(), code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Hub) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(indexHTML)
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(h.state())
	})
	mux.HandleFunc("/api/color", h.handle(func(req request) error {
		b := 100
		if req.Brightness != nil {
			b = *req.Brightness
		}
		col, err := parseColor(req.Color, b)
		if err != nil {
			return err
		}
		return h.solid(req.Device, col)
	}))
	mux.HandleFunc("/api/off", h.handle(func(req request) error {
		return h.solid(req.Device, Color{})
	}))
	mux.HandleFunc("/api/mode", h.handle(func(req request) error {
		var col *Color
		if req.Color != "" {
			c, err := parseColor(req.Color, 100)
			if err != nil {
				return err
			}
			col = &c
		}
		return h.setMode(req.Device, req.Mode, col, req.Speed, req.Brightness)
	}))
	return mux
}

func lanAddrs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && ipn.IP.IsPrivate() {
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

func fatal(msg string) {
	fmt.Println("\nERROR:", msg)
	fmt.Println("Press Enter to close.")
	bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(1)
}

func main() {
	port := flag.Int("port", 8080, "port the phone connects to")
	addr := flag.String("openrgb", "127.0.0.1:6742", "address of the OpenRGB SDK server")
	flag.Parse()

	h := &Hub{addr: *addr}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		fatal(fmt.Sprintf("could not open port %d: %v", *port, err))
	}

	fmt.Println("PC Lights Remote is running. Keep this window open.")
	fmt.Println()
	if st := h.state(); st.Connected {
		fmt.Printf("Connected to OpenRGB: %d device(s) found.\n", len(st.Devices))
	} else {
		fmt.Println("OpenRGB not reachable yet (" + st.Error + ").")
		fmt.Println("Start OpenRGB, open the 'SDK Server' tab and click 'Start Server'.")
	}
	fmt.Println()
	fmt.Println("On your phone (same Wi-Fi), open one of these in Chrome:")
	ips := lanAddrs()
	for _, ip := range ips {
		fmt.Printf("    http://%s:%d\n", ip, *port)
	}
	if len(ips) == 0 {
		fmt.Printf("    http://<this PC's IP address>:%d\n", *port)
	}
	fmt.Println()
	if err := http.Serve(ln, h.routes()); err != nil {
		fatal(err.Error())
	}
}
