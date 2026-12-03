package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// ---------- Config ----------

type Config struct {
	Listen        string `json:"listen"`
	BaseURL       string `json:"baseURL"`
	DataDir       string `json:"dataDir"`
	AdminHash     string `json:"adminPasswordHash"`
	SessionSecret string `json:"sessionSecret"`
	Logging       bool   `json:"logging"`
}

func configPath() string {
	if p := os.Getenv("PI_CONFIG"); p != "" {
		return p
	}
	exe, err := os.Executable()
	if err == nil {
		c := filepath.Join(filepath.Dir(exe), "config.json")
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return "config.json"
}

func loadConfig() (*Config, error) {
	path := configPath()
	data, err := os.ReadFile(path)
	if err == nil {
		var c Config
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, err
		}
		return &c, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	c, err := promptConfig()
	if err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	fmt.Printf("About to write config to %s:\n%s\nWrite it? [Y/n] ", path, b)
	rd := bufio.NewReader(os.Stdin)
	line, err := rd.ReadString('\n')
	if err != nil {
		return nil, errors.New("input ended; config not written")
	}
	line = strings.ToLower(strings.TrimSpace(line))
	if line == "n" || line == "no" {
		return nil, errors.New("config not written; exiting")
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return nil, fmt.Errorf("config not written: %w", err)
	}
	fmt.Println("Config written.")
	return c, nil
}

func promptConfig() (*Config, error) {
	rd := bufio.NewReader(os.Stdin)
	ask := func(prompt, def string) string {
		fmt.Printf("%s [%s]: ", prompt, def)
		line, _ := rd.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return def
		}
		return line
	}
	askYN := func(prompt string, def bool) bool {
		defStr := "Y/n"
		if !def {
			defStr = "y/N"
		}
		fmt.Printf("%s [%s]: ", prompt, defStr)
		line, _ := rd.ReadString('\n')
		line = strings.ToLower(strings.TrimSpace(line))
		if line == "" {
			return def
		}
		return line == "y" || line == "yes"
	}
	c := &Config{}
	c.Listen = ask("Listen address", ":8080")
	c.BaseURL = ask("Public base URL", "http://localhost:8080")
	c.DataDir = ask("Data directory", "data")
	c.Logging = askYN("Enable logging", true)
	pw := ""
	for {
		fmt.Print("Set admin password (min 6 chars): ")
		l, err := rd.ReadString('\n')
		pw = strings.TrimSpace(l)
		if err != nil {
			return nil, errors.New("input ended before an admin password was set; run interactively or use an existing config")
		}
		if len(pw) >= 6 {
			break
		}
		fmt.Println("Too short.")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	c.AdminHash = string(h)
	sec := make([]byte, 32)
	rand.Read(sec)
	c.SessionSecret = hex.EncodeToString(sec)
	return c, nil
}

// ---------- Data ----------

type RSVP struct {
	Coming    bool      `json:"coming"`
	Name      string    `json:"name"`
	Guests    int       `json:"guests"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// NullTime is a time.Time that unmarshals empty/absent JSON strings as the zero time.
type NullTime time.Time

func (t NullTime) MarshalJSON() ([]byte, error) {
	tt := time.Time(t)
	if tt.IsZero() {
		return []byte(`""`), nil
	}
	return json.Marshal(tt)
}

func (t *NullTime) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*t = NullTime(time.Time{})
		return nil
	}
	tt, err := time.Parse(time.RFC3339, s)
	if err != nil {
		// tolerate missing timezone
		tt, err = time.Parse("2006-01-02T15:04:05", s)
		if err != nil {
			return err
		}
	}
	*t = NullTime(tt)
	return nil
}

func (t NullTime) Time() time.Time { return time.Time(t) }

type Invitee struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Token    string      `json:"token"`
	Passcode string      `json:"passcode,omitempty"`
	RSVP     *RSVP       `json:"rsvp,omitempty"`
	CheckIns []time.Time `json:"checkIns,omitempty"`
}

type Party struct {
	ID                  string    `json:"id"`
	Slug                string    `json:"slug"`
	Title               string    `json:"title"`
	StartsAt            time.Time `json:"startsAt"`
	EndsAt              NullTime  `json:"endsAt,omitempty"`
	Location            string    `json:"location"`
	GeneralLocation     string    `json:"generalLocation,omitempty"`
	Description         string    `json:"description,omitempty"`
	HeaderImage         string    `json:"headerImage,omitempty"`
	FlyerImage          string    `json:"flyerImage,omitempty"`
	InviteMode          string    `json:"inviteMode"` // public | password | passcode | link
	Password            string    `json:"password,omitempty"`
	HeaderOnCodePage    bool      `json:"headerOnCodePage,omitempty"`
	FlyerOnCodePage     bool      `json:"flyerOnCodePage,omitempty"` // also enables the flyer in link previews
	PassStyle           string    `json:"passStyle,omitempty"`       // chars | digits | words
	PassLen             int       `json:"passLen,omitempty"`
	MaxAdditionalGuests int       `json:"maxAdditionalGuests"`
	CheckInEnabled      bool      `json:"checkInEnabled"`
	GuestListPublic     bool      `json:"guestListPublic"`
	LocationPublic      bool      `json:"locationPublic"`
	ColorScheme         string    `json:"colorScheme"`
	Invitees            []Invitee `json:"invitees"`
}

type Store struct {
	saveMu   sync.Mutex // all saves use the same temporary file
	parties  []*Party
	path     string
	filesDir string
}

func openStore(cfg *Config) (*Store, error) {
	s := &Store{
		path:     filepath.Join(cfg.DataDir, "party.json"),
		filesDir: filepath.Join(cfg.DataDir, "files"),
	}
	if err := os.MkdirAll(s.filesDir, 0o755); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, &s.parties); err != nil {
			return nil, fmt.Errorf("parse %s: %w", s.path, err)
		}
	} else if !os.IsNotExist(err) {
		// starting with an empty list here would cause the next save to replace the existing file
		return nil, err
	}
	abs, _ := filepath.Abs(s.path)
	slog.Info("party data loaded", "path", abs, "bytes", len(b), "parties", len(s.parties), "uid", os.Getuid())
	for _, dir := range []string{cfg.DataDir, s.filesDir} {
		if err := checkWritable(dir); err != nil {
			slog.Error("directory is not writable", "dir", dir, "uid", os.Getuid(), "err", err)
		}
	}
	return s, nil
}

func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

func (s *Store) save() (err error) {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	t0 := time.Now()
	var b []byte
	defer func() {
		if err != nil {
			slog.Error("party data write failed", "path", s.path, "uid", os.Getuid(), "err", err)
			return
		}
		slog.Info("party data written", "path", s.path, "bytes", len(b), "parties", len(s.parties), "ms", time.Since(t0).Milliseconds())
	}()
	b, err = json.MarshalIndent(s.parties, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) bySlug(slug string) *Party {
	for _, p := range s.parties {
		if p.Slug == slug {
			return p
		}
	}
	return nil
}
func (s *Store) byID(id string) *Party {
	for _, p := range s.parties {
		if p.ID == id {
			return p
		}
	}
	return nil
}
func (s *Store) byToken(token string) (*Party, *Invitee) {
	for _, p := range s.parties {
		for i := range p.Invitees {
			if p.Invitees[i].Token == token {
				return p, &p.Invitees[i]
			}
		}
	}
	return nil, nil
}

func randID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
func randCode() string {
	const chars = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	b := make([]byte, 6)
	rand.Read(b)
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b)
}

var wordlist = strings.Fields(`apple anchor autumn amber arrow beach basil blink bloom brave breeze butter cactus candle canyon cedar cherry chorus cinder citrus clover comet copper coral cosmic cotton crater crimson crystal daisy dawn delta diamond dolphin domino dragon dune ember evening falcon feather fern fiddle flame flint forest fossil fox galaxy garnet ginger glacier granite harbor harvest hazel heron honey horizon ivory jade jasmine jigsaw jungle juniper kernel lantern lava lemon lilac linen lotus lagoon lynx maple marigold meadow mint mirror mosaic mountain mulberry nebula nectar nightfall noble oat ocean olive onyx opal orbit orchid otter palm papaya pebble pepper petal piano picket pigeon pine pixel plum poppy prairie prism puffin quail quartz quicksand radish raven reef ripple river robin rocket rosemary ruby saffron sage sailor sandalwood sapphire satin sequoia shadow shrimp silk silver sketch slate snow soap solar spice spring spruce starling sunrise sunset syrup thistle thunder tiger timber topaz torch trellis tulip tundra turquoise unicorn vanilla velvet verse violet walnut waterfall whisper willow window winter wren zephyr zinc`)

// randomPass generates a passcode per style: chars/digits/words with given length/count.
func randomPass(style string, n int) string {
	if n < 1 {
		n = 8
	}
	switch style {
	case "digits":
		max := 1
		for i := 1; i < n; i++ {
			max *= 10
		}
		b := make([]byte, 4)
		rand.Read(b)
		v := int(binary(b)) % (max * 10)
		return fmt.Sprintf("%0*d", n, v)
	case "words":
		if n < 1 {
			n = 3
		}
		ws := make([]string, n)
		for i := range ws {
			b := make([]byte, 4)
			rand.Read(b)
			ws[i] = wordlist[int(binary(b))%len(wordlist)]
		}
		return strings.Join(ws, "-")
	default: // chars
		const pool = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789!@#$%^&*"
		b := make([]byte, n)
		rand.Read(b)
		for i := range b {
			b[i] = pool[int(b[i])%len(pool)]
		}
		return string(b)
	}
}

func binary(b []byte) uint32 {
	var v uint32
	for i, x := range b {
		if i >= 4 {
			break
		}
		v |= uint32(x) << (8 * i)
	}
	return v
}

// ---------- Sessions ----------

type Sessions struct{ secret []byte }

func (s *Sessions) sign(v string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(v))
	return hex.EncodeToString(m.Sum(nil))
}
func (s *Sessions) cookie(user string) *http.Cookie {
	val := user + "." + strconv.FormatInt(time.Now().Unix(), 10)
	return &http.Cookie{
		Name: "session", Value: val + "." + s.sign(val),
		Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: 86400 * 7,
	}
}
func (s *Sessions) expiredCookie() *http.Cookie {
	return &http.Cookie{
		Name: "session", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	}
}
func (s *Sessions) check(r *http.Request) bool {
	c, err := r.Cookie("session")
	if err != nil {
		return false
	}
	parts := strings.SplitN(c.Value, ".", 3)
	if len(parts) != 3 {
		return false
	}
	val := parts[0] + "." + parts[1]
	if subtle.ConstantTimeCompare([]byte(s.sign(val)), []byte(parts[2])) != 1 {
		return false
	}
	ts, err := strconv.ParseInt(parts[1], 10, 64)
	return err == nil && time.Since(time.Unix(ts, 0)) < 7*24*time.Hour
}
