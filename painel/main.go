// painel: servidor HTTP que roda DENTRO do Kindle e controla a tela e-ink.
// Compilar: GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 go build -ldflags "-s -w" -o painel
// Fora do Kindle (Windows/Linux de teste) ele só gera o PNG, sem mexer em nada do sistema.
package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const version = "1.0.0"

//go:embed index.html
var indexHTML []byte

// ---------- estado ----------

type State struct {
	Kind      string    `json:"kind"`   // text | image | blank
	Text      string    `json:"text"`   // conteúdo quando kind=text
	Font      string    `json:"font"`   // bold | regular | mono
	Size      int       `json:"size"`   // px; 0 = automático (maior que couber)
	Align     string    `json:"align"`  // center | left | right
	VAlign    string    `json:"valign"` // middle | top
	Invert    bool      `json:"invert"` // fundo preto, letra branca
	Rotation  int       `json:"rotation"`
	Light     int       `json:"light"` // 0..24; -1 = não mexe
	Footer    bool      `json:"footer"`
	FullEvery int       `json:"full_every"`
	SourceURL string    `json:"source_url"`
	SourceInt int       `json:"source_interval"`
	Updated   time.Time `json:"updated"`
}

var (
	mu       sync.Mutex
	st       State
	picture  image.Image // imagem enviada (kind=image)
	screen   []byte      // último PNG desenhado
	uiOn     = true      // interface da Amazon ligada (não desenhamos por cima)
	updates  int
	started  = time.Now()
	lastDraw time.Time

	isKindle    bool
	dataDir     string
	port        string
	screenW     = 1072
	screenH     = 1448
	dirty       = make(chan struct{}, 1)
	pendingFull atomic.Bool

	fontBold, fontRegular, fontMono *opentype.Font
)

func defaultState() State {
	return State{
		Kind: "text", Text: "Painel pronto", Font: "bold", Align: "center", VAlign: "middle",
		Rotation: 0, Light: -1, Footer: true, FullEvery: 10, SourceInt: 5, Updated: time.Now(),
	}
}

// ---------- utilidades ----------

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func run(name string, args ...string) (string, error) {
	if !isKindle {
		return "", fmt.Errorf("fora do kindle")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// ring de log em memória (GET /api/log)
type ring struct {
	mu    sync.Mutex
	lines []string
}

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		r.lines = append(r.lines, l)
	}
	if len(r.lines) > 300 {
		r.lines = r.lines[len(r.lines)-300:]
	}
	return len(p), nil
}

func (r *ring) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.lines, "\n") + "\n"
}

var logs = &ring{}

// ---------- persistência ----------

func saveState() {
	mu.Lock()
	b, _ := json.MarshalIndent(st, "", "  ")
	mu.Unlock()
	tmp := filepath.Join(dataDir, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0644); err != nil {
		log.Printf("salvar estado: %v", err)
		return
	}
	os.Rename(tmp, filepath.Join(dataDir, "state.json"))
}

func savePicture(img image.Image) {
	f, err := os.Create(filepath.Join(dataDir, "image.png.tmp"))
	if err != nil {
		log.Printf("salvar imagem: %v", err)
		return
	}
	png.Encode(f, img)
	f.Close()
	os.Rename(filepath.Join(dataDir, "image.png.tmp"), filepath.Join(dataDir, "image.png"))
}

func loadState() {
	st = defaultState()
	b, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err == nil {
		if err := json.Unmarshal(b, &st); err != nil {
			log.Printf("state.json inválido, usando padrão: %v", err)
			st = defaultState()
		}
	}
	if st.Kind == "image" {
		if f, err := os.Open(filepath.Join(dataDir, "image.png")); err == nil {
			picture, _, err = image.Decode(f)
			f.Close()
		}
		if picture == nil {
			st.Kind, st.Text = "text", "Painel pronto"
		}
	}
}

// ---------- renderização ----------

func face(f *opentype.Font, size int) font.Face {
	fc, _ := opentype.NewFace(f, &opentype.FaceOptions{Size: float64(size), DPI: 72, Hinting: font.HintingFull})
	return fc
}

func measure(fc font.Face, s string) int { return font.MeasureString(fc, s).Ceil() }

// quebra o texto em linhas que cabem em maxW (quebra palavra gigante no meio)
func wrap(fc font.Face, text string, maxW int) []string {
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(text, "\t", "    "), "\n") {
		cur := ""
		for _, w := range strings.Split(para, " ") {
			cand := w
			if cur != "" {
				cand = cur + " " + w
			}
			if measure(fc, cand) <= maxW {
				cur = cand
				continue
			}
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			for _, r := range w { // palavra maior que a linha
				if measure(fc, cur+string(r)) > maxW && cur != "" {
					out = append(out, cur)
					cur = ""
				}
				cur += string(r)
			}
		}
		out = append(out, cur)
	}
	return out
}

func pickFont(name string) *opentype.Font {
	switch name {
	case "regular":
		return fontRegular
	case "mono":
		return fontMono
	}
	return fontBold
}

// maior fonte que cabe. Prefere não quebrar linhas (bom pra dados); só quebra
// se sem quebra o texto ficaria pequeno demais (< 60% do tamanho com quebra).
func autoFit(f *opentype.Font, text string, area image.Rectangle) (int, font.Face, []string, int) {
	paras := len(strings.Split(text, "\n"))
	best := func(allowWrap bool) (int, font.Face, []string, int) {
		size := min(area.Dy()/3, 260)
		for ; size > 12; size -= max(2, size/14) {
			fc := face(f, size)
			lines := wrap(fc, text, area.Dx())
			lineH := int(float64(fc.Metrics().Height.Ceil()) * 1.1)
			if lineH*len(lines) <= area.Dy() && (allowWrap || len(lines) == paras) && wordsFit(fc, text, area.Dx()) {
				return size, fc, lines, lineH
			}
		}
		fc := face(f, 12)
		return 12, fc, wrap(fc, text, area.Dx()), int(float64(fc.Metrics().Height.Ceil()) * 1.1)
	}
	ws, wfc, wl, wh := best(true)
	ns, nfc, nl, nh := best(false)
	if float64(ns) >= 0.6*float64(ws) {
		return ns, nfc, nl, nh
	}
	return ws, wfc, wl, wh
}

// nenhuma palavra sozinha passa da largura (senão teria que cortar no meio)
func wordsFit(fc font.Face, text string, maxW int) bool {
	for _, w := range strings.Fields(text) {
		if measure(fc, w) > maxW {
			return false
		}
	}
	return true
}

// texto que não é UTF-8 válido (ex.: cliente mandando Latin-1/Windows-1252) vira UTF-8
func toUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	rs := make([]rune, len(b))
	for i, c := range b {
		rs[i] = rune(c)
	}
	return string(rs)
}

func drawText(dst *image.Gray, area image.Rectangle, s State) {
	f := pickFont(s.Font)
	size := s.Size
	var fc font.Face
	var lines []string
	lineH := 0
	if size > 0 {
		fc = face(f, size)
		lines = wrap(fc, s.Text, area.Dx())
		lineH = int(float64(fc.Metrics().Height.Ceil()) * 1.1)
	} else {
		size, fc, lines, lineH = autoFit(f, s.Text, area)
	}
	total := lineH * len(lines)
	y := area.Min.Y
	if s.VAlign != "top" && total < area.Dy() {
		y += (area.Dy() - total) / 2
	}
	asc := fc.Metrics().Ascent.Ceil()
	d := &font.Drawer{Dst: dst, Src: image.NewUniform(color.Gray{0}), Face: fc}
	for _, l := range lines {
		if y+lineH > area.Max.Y+lineH/3 {
			break
		}
		w := measure(fc, l)
		x := area.Min.X
		switch s.Align {
		case "center", "":
			x += (area.Dx() - w) / 2
		case "right":
			x = area.Max.X - w
		}
		d.Dot = fixed.P(x, y+asc)
		d.DrawString(l)
		y += lineH
	}
}

func drawPicture(dst *image.Gray, area image.Rectangle, img image.Image) {
	b := img.Bounds()
	sc := min(float64(area.Dx())/float64(b.Dx()), float64(area.Dy())/float64(b.Dy()))
	w, h := int(float64(b.Dx())*sc), int(float64(b.Dy())*sc)
	x0 := area.Min.X + (area.Dx()-w)/2
	y0 := area.Min.Y + (area.Dy()-h)/2
	xdraw.CatmullRom.Scale(dst, image.Rect(x0, y0, x0+w, y0+h), img, b, xdraw.Over, nil)
}

func rotate(src *image.Gray, deg int) *image.Gray {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	switch deg {
	case 90: // horário
		dst := image.NewGray(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Pix[x*dst.Stride+(h-1-y)] = src.Pix[y*src.Stride+x]
			}
		}
		return dst
	case 180:
		dst := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Pix[(h-1-y)*dst.Stride+(w-1-x)] = src.Pix[y*src.Stride+x]
			}
		}
		return dst
	case 270:
		dst := image.NewGray(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Pix[(w-1-x)*dst.Stride+y] = src.Pix[y*src.Stride+x]
			}
		}
		return dst
	}
	return src
}

func footerText() string {
	parts := []string{}
	if ip := wifiIP(); ip != "" {
		parts = append(parts, ip+":"+port)
	} else {
		parts = append(parts, "sem wi-fi")
	}
	if pct, chg, ok := battery(); ok {
		b := fmt.Sprintf("bateria %d%%", pct)
		if chg {
			b += " (carregando)"
		}
		parts = append(parts, b)
	}
	parts = append(parts, time.Now().Format("02/01 15:04"))
	return strings.Join(parts, "  ·  ")
}

func render(s State, pic image.Image) []byte {
	cw, ch := screenW, screenH
	if s.Rotation == 90 || s.Rotation == 270 {
		cw, ch = screenH, screenW
	}
	c := image.NewGray(image.Rect(0, 0, cw, ch))
	for i := range c.Pix {
		c.Pix[i] = 255
	}
	footerH := 0
	if s.Footer {
		footerH = 56
	}
	switch s.Kind {
	case "text":
		m := cw / 18
		drawText(c, image.Rect(m, m, cw-m, ch-m-footerH), s)
	case "image":
		if pic != nil {
			drawPicture(c, image.Rect(0, 0, cw, ch-footerH), pic)
		}
	}
	if s.Footer {
		y := ch - footerH
		for x := 24; x < cw-24; x++ {
			c.Pix[(y+4)*c.Stride+x] = 0
			c.Pix[(y+5)*c.Stride+x] = 0
		}
		fc := face(fontMono, 26)
		d := &font.Drawer{Dst: c, Src: image.NewUniform(color.Gray{0}), Face: fc, Dot: fixed.P(24, y+40)}
		d.DrawString(footerText())
	}
	if s.Invert {
		for i := range c.Pix {
			c.Pix[i] = 255 - c.Pix[i]
		}
	}
	out := rotate(c, s.Rotation)
	var buf bytes.Buffer
	png.Encode(&buf, out)
	return buf.Bytes()
}

// ---------- tela ----------

func requestDraw(full bool) {
	if full {
		pendingFull.Store(true)
	}
	select {
	case dirty <- struct{}{}:
	default:
	}
}

func drawLoop() {
	for range dirty {
		mu.Lock()
		s, pic, ui := st, picture, uiOn
		mu.Unlock()
		if ui {
			continue
		}
		full := pendingFull.Swap(false)
		b := render(s, pic)
		mu.Lock()
		screen = b
		updates++
		if s.FullEvery > 0 && updates%s.FullEvery == 0 {
			full = true
		}
		lastDraw = time.Now()
		mu.Unlock()
		if err := os.WriteFile("/tmp/painel-screen.png.tmp", b, 0644); err != nil && isKindle {
			log.Printf("escrever png: %v", err)
			continue
		}
		os.Rename("/tmp/painel-screen.png.tmp", "/tmp/painel-screen.png")
		if !isKindle {
			continue
		}
		args := []string{"-g", "/tmp/painel-screen.png"}
		if full {
			args = append([]string{"-f"}, args...)
		}
		if out, err := run("eips", args...); err != nil {
			log.Printf("eips falhou: %v %s", err, out)
		}
	}
}

// ---------- sistema do Kindle ----------

func wifiIP() string {
	for _, name := range []string{"wlan0", "wlan1", "eth0"} {
		ifc, err := net.InterfaceByName(name)
		if err != nil {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
				return ipn.IP.String()
			}
		}
	}
	return ""
}

func battery() (int, bool, bool) {
	if out, err := run("lipc-get-prop", "com.lab126.powerd", "battLevel"); err == nil {
		if pct, err := strconv.Atoi(out); err == nil {
			chg, _ := run("lipc-get-prop", "com.lab126.powerd", "isCharging")
			return pct, chg == "1", true
		}
	}
	caps, _ := filepath.Glob("/sys/class/power_supply/*/capacity")
	for _, c := range caps {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		pct, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			continue
		}
		status, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "status"))
		return pct, strings.HasPrefix(strings.TrimSpace(string(status)), "Charging"), true
	}
	return 0, false, false
}

func getLight() int {
	out, err := run("lipc-get-prop", "com.lab126.powerd", "flIntensity")
	if err != nil {
		return -1
	}
	v, err := strconv.Atoi(out)
	if err != nil {
		return -1
	}
	return v
}

func setLight(level int) error {
	if !isKindle {
		return nil
	}
	out, err := run("lipc-set-prop", "com.lab126.powerd", "flIntensity", strconv.Itoa(level))
	if err == nil {
		return nil
	}
	log.Printf("lipc flIntensity falhou (%v %s), tentando sysfs", err, out)
	bl, _ := filepath.Glob("/sys/class/backlight/*/brightness")
	for _, p := range bl {
		maxB := 24
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(p), "max_brightness")); err == nil {
			maxB, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if os.WriteFile(p, []byte(strconv.Itoa(level*maxB/24)), 0644) == nil {
			return nil
		}
	}
	return fmt.Errorf("não consegui mudar a luz: %v %s", err, out)
}

type led struct {
	Name       string `json:"name"`
	Brightness int    `json:"brightness"`
	Max        int    `json:"max"`
}

func listLEDs() []led {
	var out []led
	dirs, _ := filepath.Glob("/sys/class/leds/*")
	for _, d := range dirs {
		l := led{Name: filepath.Base(d)}
		if b, err := os.ReadFile(filepath.Join(d, "brightness")); err == nil {
			l.Brightness, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if b, err := os.ReadFile(filepath.Join(d, "max_brightness")); err == nil {
			l.Max, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		out = append(out, l)
	}
	return out
}

func mntUsMounted() bool {
	b, err := os.ReadFile("/proc/mounts")
	return err == nil && strings.Contains(string(b), " /mnt/us ")
}

func openFirewall() {
	rules := [][]string{
		{"INPUT", "-p", "tcp", "--dport", port, "-j", "ACCEPT"},
		{"INPUT", "-p", "icmp", "-j", "ACCEPT"},
	}
	for _, r := range rules {
		if _, err := run("iptables", append([]string{"-C"}, r...)...); err != nil {
			if out, err := run("iptables", append([]string{"-I", r[0], "1"}, r[1:]...)...); err != nil {
				log.Printf("iptables %v: %v %s", r, err, out)
			}
		}
	}
}

func stopKindleUI() {
	run("lipc-set-prop", "com.lab126.powerd", "preventScreenSaver", "1")
	if _, err := run("stop", "lab126_gui"); err != nil {
		run("stop", "framework")
	}
	run("initctl", "stop", "webreader")
	time.Sleep(2 * time.Second)
	run("lipc-set-prop", "com.lab126.cmd", "wirelessEnable", "1")
	mu.Lock()
	uiOn = false
	light := st.Light
	mu.Unlock()
	if light >= 0 {
		setLight(light)
	}
	log.Printf("interface da Amazon desligada; painel no controle da tela")
	requestDraw(true)
}

func startKindleUI() {
	mu.Lock()
	uiOn = true
	mu.Unlock()
	run("lipc-set-prop", "com.lab126.powerd", "preventScreenSaver", "0")
	if _, err := run("start", "lab126_gui"); err != nil {
		run("start", "framework")
	}
	log.Printf("interface da Amazon ligada")
}

// no boot: espera o /mnt/us (se o Kindle estiver em modo USB no PC, espera ejetar) e assume a tela
func takeOver() {
	for !mntUsMounted() {
		time.Sleep(3 * time.Second)
	}
	time.Sleep(10 * time.Second)
	stopKindleUI()
}

func keepAwake() {
	for range time.Tick(60 * time.Second) {
		mu.Lock()
		ui := uiOn
		mu.Unlock()
		if !ui {
			run("lipc-set-prop", "com.lab126.powerd", "preventScreenSaver", "1")
		}
	}
}

func wifiWatchdog() {
	misses := 0
	for range time.Tick(20 * time.Second) {
		if wifiIP() != "" {
			misses = 0
			continue
		}
		misses++
		if misses >= 6 {
			log.Printf("wi-fi sem IP há 2 min; religando o rádio")
			run("lipc-set-prop", "com.lab126.cmd", "wirelessEnable", "0")
			time.Sleep(3 * time.Second)
			run("lipc-set-prop", "com.lab126.cmd", "wirelessEnable", "1")
			misses = 0
		}
	}
}

// rodapé (hora/bateria) atualiza sozinho a cada 10 min
func footerTicker() {
	for range time.Tick(10 * time.Minute) {
		mu.Lock()
		f := st.Footer
		mu.Unlock()
		if f {
			requestDraw(false)
		}
	}
}

// modo "puxar": busca uma URL periodicamente (imagem ou texto)
func sourcePoller() {
	client := &http.Client{Timeout: 15 * time.Second}
	var lastSum [20]byte
	lastURL := ""
	for {
		mu.Lock()
		url, iv := st.SourceURL, st.SourceInt
		mu.Unlock()
		if iv < 1 {
			iv = 1
		}
		if url == "" {
			lastURL = ""
			time.Sleep(2 * time.Second)
			continue
		}
		if url != lastURL {
			lastSum, lastURL = [20]byte{}, url
		}
		resp, err := client.Get(url)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
			resp.Body.Close()
			sum := sha1.Sum(body)
			if resp.StatusCode == 200 && sum != lastSum {
				lastSum = sum
				ct := resp.Header.Get("Content-Type")
				if strings.HasPrefix(ct, "image/") {
					if img, _, err := image.Decode(bytes.NewReader(body)); err == nil {
						mu.Lock()
						picture, st.Kind, st.Updated = img, "image", time.Now()
						mu.Unlock()
						requestDraw(false)
					}
				} else {
					mu.Lock()
					st.Kind, st.Text, st.Updated = "text", toUTF8(body), time.Now()
					mu.Unlock()
					requestDraw(false)
				}
			}
		}
		time.Sleep(time.Duration(iv) * time.Second)
	}
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

func status() map[string]any {
	pct, chg, ok := battery()
	mu.Lock()
	defer mu.Unlock()
	s := map[string]any{
		"version": version, "ip": wifiIP(), "port": port,
		"screen": map[string]int{"w": screenW, "h": screenH},
		"kindle_ui": uiOn, "uptime_s": int(time.Since(started).Seconds()),
		"updates": updates, "last_draw": lastDraw, "light_now": getLight(),
		"state": st,
	}
	if ok {
		s["battery"] = pct
		s["charging"] = chg
	}
	return s
}

type textReq struct {
	Text   *string `json:"text"`
	Font   string  `json:"font"`
	Size   int     `json:"size"`
	Align  string  `json:"align"`
	VAlign string  `json:"valign"`
	Invert bool    `json:"invert"`
}

type settingsReq struct {
	Rotation  *int    `json:"rotation"`
	Light     *int    `json:"light"`
	Footer    *bool   `json:"footer"`
	FullEvery *int    `json:"full_every"`
	SourceURL *string `json:"source_url"`
	SourceInt *int    `json:"source_interval"`
}

func isJSON(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "application/json"
}

func routes() *http.ServeMux {
	m := http.NewServeMux()

	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})

	m.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, status()) })

	m.HandleFunc("GET /api/screen.png", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		b := screen
		s, pic := st, picture
		mu.Unlock()
		if b == nil {
			b = render(s, pic)
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})

	m.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, logs.String())
	})

	m.HandleFunc("POST /api/text", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		req := textReq{}
		if isJSON(r) {
			body = []byte(toUTF8(body))
			if err := json.Unmarshal(body, &req); err != nil || req.Text == nil {
				fail(w, 400, `JSON precisa de "text"`)
				return
			}
		} else {
			t := toUTF8(body)
			req.Text = &t
		}
		if req.Font == "" {
			req.Font = "bold"
		}
		if req.Align == "" {
			req.Align = "center"
		}
		if req.VAlign == "" {
			req.VAlign = "middle"
		}
		mu.Lock()
		st.Kind, st.Text, st.Font, st.Size = "text", *req.Text, req.Font, req.Size
		st.Align, st.VAlign, st.Invert, st.Updated = req.Align, req.VAlign, req.Invert, time.Now()
		mu.Unlock()
		saveState()
		requestDraw(false)
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	m.HandleFunc("POST /api/image", func(w http.ResponseWriter, r *http.Request) {
		var src io.Reader = r.Body
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
			f, _, err := r.FormFile("file")
			if err != nil {
				fail(w, 400, `formulário precisa do campo "file"`)
				return
			}
			defer f.Close()
			src = f
		}
		body, _ := io.ReadAll(io.LimitReader(src, 20<<20))
		img, _, err := image.Decode(bytes.NewReader(body))
		if err != nil {
			fail(w, 400, "imagem inválida (use PNG, JPEG ou GIF): "+err.Error())
			return
		}
		// guarda reduzida e em cinza (cabe em qualquer rotação)
		b := img.Bounds()
		sc := min(1.0, float64(max(screenW, screenH))/float64(max(b.Dx(), b.Dy())))
		g := image.NewGray(image.Rect(0, 0, max(1, int(float64(b.Dx())*sc)), max(1, int(float64(b.Dy())*sc))))
		for i := range g.Pix {
			g.Pix[i] = 255
		}
		xdraw.CatmullRom.Scale(g, g.Bounds(), img, b, xdraw.Over, nil)
		mu.Lock()
		picture, st.Kind, st.Updated = g, "image", time.Now()
		mu.Unlock()
		savePicture(g)
		saveState()
		requestDraw(true)
		writeJSON(w, 200, map[string]any{"ok": true, "w": g.Bounds().Dx(), "h": g.Bounds().Dy()})
	})

	m.HandleFunc("POST /api/clear", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st.Kind, st.Updated = "blank", time.Now()
		mu.Unlock()
		saveState()
		requestDraw(true)
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	m.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		requestDraw(true)
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	settings := func(w http.ResponseWriter, r *http.Request) {
		var req settingsReq
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			fail(w, 400, "JSON inválido: "+err.Error())
			return
		}
		if req.Rotation != nil && *req.Rotation != 0 && *req.Rotation != 90 && *req.Rotation != 180 && *req.Rotation != 270 {
			fail(w, 400, "rotation tem que ser 0, 90, 180 ou 270")
			return
		}
		if req.Light != nil && (*req.Light < -1 || *req.Light > 24) {
			fail(w, 400, "light vai de 0 a 24 (-1 = não mexer)")
			return
		}
		mu.Lock()
		redraw, full := false, false
		if req.Rotation != nil && *req.Rotation != st.Rotation {
			st.Rotation, redraw, full = *req.Rotation, true, true
		}
		if req.Footer != nil {
			st.Footer, redraw = *req.Footer, true
		}
		if req.FullEvery != nil {
			st.FullEvery = max(0, *req.FullEvery)
		}
		if req.SourceURL != nil {
			st.SourceURL = strings.TrimSpace(*req.SourceURL)
		}
		if req.SourceInt != nil {
			st.SourceInt = max(1, *req.SourceInt)
		}
		var light *int
		if req.Light != nil {
			st.Light = *req.Light
			if !uiOn && *req.Light >= 0 {
				light = req.Light
			}
		}
		mu.Unlock()
		saveState()
		if light != nil {
			if err := setLight(*light); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
		if redraw {
			requestDraw(full)
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	}
	for _, p := range []string{"/api/settings", "/api/rotation", "/api/light", "/api/footer", "/api/source"} {
		m.HandleFunc("POST "+p, settings)
	}

	m.HandleFunc("POST /api/kindle-ui", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			On *bool `json:"on"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.On == nil {
			fail(w, 400, `mande {"on": true} ou {"on": false}`)
			return
		}
		if *req.On {
			go startKindleUI()
		} else {
			go stopKindleUI()
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	m.HandleFunc("POST /api/reboot", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
		go func() { time.Sleep(time.Second); log.Printf("reboot pedido pela API"); run("reboot") }()
	})

	m.HandleFunc("GET /api/leds", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, listLEDs()) })

	m.HandleFunc("POST /api/led", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name       string `json:"name"`
			Brightness int    `json:"brightness"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" || strings.ContainsAny(req.Name, "/.") {
			fail(w, 400, `mande {"name": "<nome de /api/leds>", "brightness": N}`)
			return
		}
		p := filepath.Join("/sys/class/leds", req.Name, "brightness")
		if err := os.WriteFile(p, []byte(strconv.Itoa(req.Brightness)), 0644); err != nil {
			fail(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	return m
}

func cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func detectScreen() {
	out, err := run("eips", "-i")
	if err != nil {
		return
	}
	var xres, yres int
	fs := strings.Fields(out)
	for i := 0; i+1 < len(fs); i++ {
		switch fs[i] {
		case "xres:":
			xres, _ = strconv.Atoi(fs[i+1])
		case "yres:":
			yres, _ = strconv.Atoi(fs[i+1])
		}
	}
	if xres > 100 && yres > 100 {
		screenW, screenH = xres, yres
	}
}

func main() {
	isKindle = fileExists("/usr/bin/lipc-set-prop")
	port = envOr("PAINEL_PORT", "8080")
	if isKindle {
		closeMntUsFds()
		dataDir = envOr("PAINEL_DATA", "/var/local/painel")
	} else {
		dataDir = envOr("PAINEL_DATA", "./data")
	}
	os.MkdirAll(dataDir, 0755)
	log.SetOutput(io.MultiWriter(os.Stdout, logs))
	log.SetFlags(log.LstdFlags)

	fontBold, _ = opentype.Parse(gobold.TTF)
	fontRegular, _ = opentype.Parse(goregular.TTF)
	fontMono, _ = opentype.Parse(gomono.TTF)

	loadState()
	log.Printf("painel %s iniciando (kindle=%v, dados=%s)", version, isKindle, dataDir)

	go drawLoop()
	if isKindle {
		detectScreen()
		openFirewall()
		go takeOver()
		go keepAwake()
		go wifiWatchdog()
	} else {
		uiOn = false
		requestDraw(true)
	}
	go footerTicker()
	go sourcePoller()

	srv := &http.Server{Addr: ":" + port, Handler: cors(routes()), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("API em http://%s:%s (tela %dx%d)", wifiIP(), port, screenW, screenH)
	log.Fatal(srv.ListenAndServe())
}
