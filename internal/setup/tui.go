// Package setup is the installer's interactive part: a terminal form (fields, choices, check
// boxes) that scripts/install.sh opens before it installs anything. The form only collects
// answers; the script does the work with them, so a run without a terminal (flags only) does
// exactly the same.
package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/vyto4ka/vynel/internal/node/agent"
	"github.com/vyto4ka/vynel/internal/node/firewall"
	"github.com/vyto4ka/vynel/internal/panel/backup"
	"github.com/vyto4ka/vynel/internal/termui"
	"github.com/vyto4ka/vynel/internal/xrayconf"
)

// Options is what the script knows before asking.
type Options struct {
	Installed   string // aio | panel | node | "" (nothing)
	Version     string // installed vynel version
	PublicIP    string
	Country     string
	Domain      string // prefilled from flags
	Email       string
	Token       string
	Restore     string // prefilled from --restore
	MigrateFrom string // prefilled from --migrate-from
	State       string // file that keeps the answers between runs ("" — do not keep)
}

// Answers go back to the script as shell variables.
type Answers struct {
	Mode, Domain, SubDomain, Email, Name, Country, PublicIP, VPNIP, SubIP string
	GatewayListen, AdminLogin, BotToken, Restore, MigrateFrom, UsersFile  string
	Token                                                                 string
	BackupPassword                                                        string `json:"-"`
	SubPath, PanelPath                                                    string
	LoginMode, SessionPaths                                               string // password | link | miniapp; "yes" = random path per session
	Manual                                                                bool
	Firewall, SSHKeysOnly, SSHPort                                        string
	Purge                                                                 bool
}

// ErrAborted is returned when the admin leaves the form.
var ErrAborted = errors.New("aborted")

// ErrNoTTY is returned when /dev/tty cannot be opened as an interactive terminal.
var ErrNoTTY = errors.New("no terminal")

var pathRe = regexp.MustCompile(`^/?[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*/?$`)

// cleanPath turns "sub", "/sub", "sub/" into "/sub/"; empty stays empty.
func cleanPath(p string) string {
	p = strings.Trim(strings.TrimSpace(p), "/")
	if p == "" {
		return ""
	}
	return "/" + p + "/"
}

// cleanSubPath is like cleanPath, except an explicit "/" stays "/" (root subscription links).
func cleanSubPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "/" {
		return "/"
	}
	return cleanPath(p)
}

var (
	domainRe  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)
	loginRe   = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)
	countryRe = regexp.MustCompile(`^[A-Za-z]{2}$`)
	botRe     = regexp.MustCompile(`^\d+:[A-Za-z0-9_-]{20,}$`)
)

func cleanDomain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

func validDomain(s string) error {
	d := cleanDomain(s)
	if len(d) > 253 || !domainRe.MatchString(d) {
		return errors.New("это не похоже на домен, пример: nl.example.com")
	}
	for _, l := range strings.Split(d, ".") {
		if len(l) == 0 || len(l) > 63 {
			return errors.New("это не похоже на домен, пример: nl.example.com")
		}
	}
	return nil
}

const (
	defaultDNSNegTTL   = 5 * time.Second
	defaultDNSDebounce = 300 * time.Millisecond
)

type dnsEntry struct {
	status    DNSStatus
	checkedAt time.Time
}

// dnsCache keeps DNS lookups out of the typing path: DescriptionFunc reads cached results and
// schedules a debounced background lookup, while negative results expire quickly so a newly
// created A record shows up on recheck.
type dnsCache struct {
	mu       sync.Mutex
	m        map[string]dnsEntry
	pending  map[string]bool
	latest   map[string]string
	negTTL   time.Duration
	debounce time.Duration
	now      func() time.Time
	lookup   func(ctx context.Context, domain, want string) DNSStatus
}

func newDNSCache() *dnsCache {
	return &dnsCache{
		m:        map[string]dnsEntry{},
		pending:  map[string]bool{},
		latest:   map[string]string{},
		negTTL:   defaultDNSNegTTL,
		debounce: defaultDNSDebounce,
		now:      time.Now,
		lookup:   CheckDomain,
	}
}

func (c *dnsCache) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *dnsCache) negExpiry() time.Duration {
	if c.negTTL > 0 {
		return c.negTTL
	}
	return defaultDNSNegTTL
}

func (c *dnsCache) doLookup(ctx context.Context, domain, want string) DNSStatus {
	if c.lookup != nil {
		return c.lookup(ctx, domain, want)
	}
	return CheckDomain(ctx, domain, want)
}

func (c *dnsCache) freshLocked(key string) (DNSStatus, bool) {
	e, ok := c.m[key]
	if !ok {
		return DNSStatus{}, false
	}
	if e.status.OK {
		return e.status, true
	}
	if !e.checkedAt.IsZero() && c.nowTime().Sub(e.checkedAt) < c.negExpiry() {
		return e.status, true
	}
	return DNSStatus{}, false
}

// peek returns a cached DNS status without blocking the typing loop, triggering a debounced
// background refresh when no fresh entry exists.
func (c *dnsCache) peek(domain, want string) string {
	domain = cleanDomain(domain)
	if !domainRe.MatchString(domain) || want == "" {
		return ""
	}
	key := domain + "@" + want
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]dnsEntry{}
	}
	if c.pending == nil {
		c.pending = map[string]bool{}
	}
	if c.latest == nil {
		c.latest = map[string]string{}
	}
	if st, ok := c.freshLocked(key); ok {
		c.mu.Unlock()
		return st.Message
	}
	prev, hadPrev := c.m[key]
	c.latest[want] = domain
	if !c.pending[key] {
		c.pending[key] = true
		wait := c.debounce
		go func(d, w, k string, delay time.Duration) {
			if delay > 0 {
				time.Sleep(delay)
			}
			c.mu.Lock()
			if c.latest[w] != d {
				delete(c.pending, k)
				c.mu.Unlock()
				return
			}
			c.mu.Unlock()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			st := c.doLookup(ctx, d, w)
			cancel()

			c.mu.Lock()
			c.m[k] = dnsEntry{status: st, checkedAt: c.nowTime()}
			delete(c.pending, k)
			c.mu.Unlock()
		}(domain, want, key, wait)
	}
	c.mu.Unlock()
	if hadPrev {
		return prev.status.Message
	}
	return "… проверка DNS для " + domain
}

// status performs a synchronous lookup when no fresh entry is cached (used on the summary screen).
func (c *dnsCache) status(domain, want string) DNSStatus {
	domain = cleanDomain(domain)
	if !domainRe.MatchString(domain) || want == "" {
		return DNSStatus{OK: true}
	}
	key := domain + "@" + want
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]dnsEntry{}
	}
	st, ok := c.freshLocked(key)
	c.mu.Unlock()
	if !ok {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		st = c.doLookup(ctx, domain, want)
		cancel()
		c.mu.Lock()
		c.m[key] = dnsEntry{status: st, checkedAt: c.nowTime()}
		c.mu.Unlock()
	}
	return st
}

func (c *dnsCache) reset() {
	c.mu.Lock()
	c.m = map[string]dnsEntry{}
	c.mu.Unlock()
}

// localIPs are the interface addresses, the primary first.
func localIPs() []string {
	var ips []string
	for _, a := range agent.LocalAddresses() {
		if net.ParseIP(a.Ip).To4() == nil {
			continue
		}
		if a.Primary {
			ips = append([]string{a.Ip}, ips...)
		} else {
			ips = append(ips, a.Ip)
		}
	}
	return ips
}

func isPrivate(ip string) bool {
	p := net.ParseIP(ip)
	return p != nil && (p.IsPrivate() || (p.To4() != nil && p.To4()[0] == 100 && p.To4()[1]&0xc0 == 64))
}

// sshFacts: whether keys are installed, whether passwords are accepted, the ports.
func sshFacts() (keys, password bool, ports []int) {
	files, _ := filepath.Glob("/home/*/.ssh/authorized_keys")
	for _, f := range append([]string{"/root/.ssh/authorized_keys"}, files...) {
		b, err := os.ReadFile(f)
		if err == nil && sshKeyLine.Match(b) {
			keys = true
		}
	}
	if out, err := exec.Command("sshd", "-T").Output(); err == nil {
		password = sshPasswordOn.Match(out)
	}
	return keys, password, firewall.SSHPorts(context.Background())
}

func countryName(cc string) string { return or(xrayconf.CountryName(cc), "VPN") }

var installedNames = map[string]string{"aio": "панель + нода (всё на одном сервере)", "panel": "панель", "node": "нода", "node-manual": "ручная нода", "": "ничего"}

var (
	sshKeyLine    = regexp.MustCompile(`(?m)^(ssh-|ecdsa-|sk-)`)
	sshPasswordOn = regexp.MustCompile(`(?m)^passwordauthentication yes`)
)

// Run shows the form and returns the answers.
func Run(o Options) (*Answers, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, ErrNoTTY
	}
	defer tty.Close()
	if !term.IsTerminal(int(tty.Fd())) {
		return nil, ErrNoTTY
	}
	// Never ask the terminal for its background colour: some SSH clients do not answer and the
	// form would hang before it is drawn. Servers are administered from dark terminals anyway.
	lipgloss.SetHasDarkBackground(true)
	a := &Answers{Domain: o.Domain, Email: o.Email, Token: o.Token, Restore: o.Restore, MigrateFrom: o.MigrateFrom, PublicIP: o.PublicIP, Country: strings.ToUpper(o.Country),
		AdminLogin: "admin", GatewayListen: ":9443", LoginMode: "password"}
	nodes := true
	var sec []string
	saved := loadState(o.State)
	if saved != nil {
		a.restore(&saved.Answers, o)
		sec = saved.Security
		if saved.Nodes != nil {
			nodes = *saved.Nodes
		}
	}
	skipSave := false
	// Whatever happens next (done, cancelled, Ctrl+C, the SSH session dropped), the answers so far
	// survive a restart.
	save := func() {
		if !skipSave && a.Mode != "update" && a.Mode != "uninstall" {
			saveState(o.State, &state{Answers: *a, Security: sec, Nodes: &nodes})
		}
	}
	defer save()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP, syscall.SIGTERM)
	defer signal.Stop(hup)
	go func() {
		<-hup
		save()
		os.Exit(2)
	}()
	// Look for a domain the server already has while the first question is on screen.
	detected := make(chan string, 1)
	go func() { detected <- DetectDomain(context.Background(), a.PublicIP) }()
	th := termui.Theme()
	run := func(groups ...*huh.Group) error {
		// WithProgramOptions() clears huh's default WithReportFocus() and stderr output so
		// everything reads and draws directly on /dev/tty without leaking focus sequences.
		err := huh.NewForm(groups...).WithTheme(th).WithShowHelp(true).
			WithProgramOptions().WithInput(tty).WithOutput(tty).Run()
		if errors.Is(err, huh.ErrUserAborted) {
			return ErrAborted
		}
		return err
	}

	// 1. What to do.
	installed := o.Installed != ""
	modes := []huh.Option[string]{}
	if !installed {
		modes = append(modes,
			huh.NewOption("Всё на этом сервере: панель + VPN   · проще всего начать с этого", "aio"),
			huh.NewOption("Только панель                       · VPN-ноды на других серверах", "panel"),
			huh.NewOption("Восстановить из бэкапа              · переезд или возврат 1 в 1 (.tar.gz / .age)", "restore"),
			huh.NewOption("Переезд со старой панели по токену  · перенос одной командой (vynm1.…)", "migrate"),
			huh.NewOption("Только VPN-нода                     · нужен токен из панели", "node"),
			huh.NewOption("Нода (ручная)                       · nginx и сеть вы настраиваете сами", "node-manual"))
		if strings.TrimSpace(o.MigrateFrom) != "" {
			a.Mode = "migrate"
		} else if strings.TrimSpace(o.Restore) != "" {
			a.Mode = "restore"
		}
	} else {
		modes = append(modes,
			huh.NewOption("Обновить                            · данные сохранятся", "update"),
			huh.NewOption("Защитить сервер                     · файрвол, SSH по ключу, порт SSH", "harden"))
		if o.Installed == "aio" {
			modes = append(modes, huh.NewOption("Перенастроить                       · домены, IP, бот (данные сохранятся)", "aio"))
		}
		if o.Installed == "panel" {
			modes = append(modes, huh.NewOption("Перенастроить                       · домены, бот (данные сохранятся)", "panel"))
		}
		if o.Installed == "node" || o.Installed == "node-manual" {
			modes = append(modes, huh.NewOption("Переподключить к панели             · новый токен (данные Xray сохранятся)", o.Installed))
		}
	}
	modes = append(modes, huh.NewOption("Удалить", "uninstall"))
	header := "Сейчас на сервере: " + installedNames[o.Installed]
	if o.Version != "" {
		header += " · " + o.Version
	}
	if saved != nil && saved.Mode != "update" && saved.Mode != "uninstall" && o.Restore == "" && o.MigrateFrom == "" {
		for _, m := range modes {
			if m.Value == saved.Mode {
				a.Mode = saved.Mode
				header += "\nОтветы прошлого запуска подставлены: можно продолжить с того же места"
			}
		}
	}
	if err := run(huh.NewGroup(
		huh.NewSelect[string]().Title("vynel — установка").Description(header).Options(modes...).Value(&a.Mode),
	)); err != nil {
		return nil, err
	}

	// Pre-flight: verify systemd, free disk space and every default port required by the
	// chosen mode before asking questions or installing packages. Reinstalls are exempt because
	// vynel itself already holds those ports; manual nodes skip port checks.
	if (a.Mode == "aio" || a.Mode == "panel" || a.Mode == "restore" || a.Mode == "migrate" || a.Mode == "node" || a.Mode == "node-manual") && !installed {
		if err := CheckPreflight(a.Mode); err != nil {
			skipSave = true
			_ = run(huh.NewGroup(
				huh.NewNote().Title("Сервер не готов к установке").Next(true).Description(err.Error()),
			))
			return nil, err
		}
	}

	switch a.Mode {
	case "update":
		ok := true
		if err := run(huh.NewGroup(huh.NewConfirm().Title("Обновить vynel, Xray и nginx до свежих версий?").
			Description("Пользователи, ключи и настройки сохраняются. Если новая версия не запустится, вернётся прежняя.").
			Affirmative("Обновить").Negative("Отмена").Value(&ok))); err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrAborted
		}
		return a, nil
	case "uninstall":
		ok := false
		if err := run(huh.NewGroup(
			huh.NewConfirm().Title("Удалить и все данные?").Description("Пользователи, ключи, сертификаты. «Нет» — удалить только службы, данные останутся.").
				Affirmative("Да, всё").Negative("Нет, только службы").Value(&a.Purge),
			huh.NewConfirm().Title("Точно удалить vynel с этого сервера?").Affirmative("Удалить").Negative("Отмена").Value(&ok),
		)); err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrAborted
		}
		return a, nil
	}

	cache := newDNSCache()
	ips := localIPs()
	publicOf := func(ip string) string {
		if ip == "" || isPrivate(ip) {
			return a.PublicIP
		}
		return ip
	}

	selectedMode := a.Mode
	if selectedMode == "restore" && strings.TrimSpace(a.Restore) == "" {
		a.Restore = detectBackupCandidate()
	}

	// A domain found on the server is offered greyed out: Enter keeps it, typing replaces it.
	found := ""
	if a.Mode == "aio" || a.Mode == "panel" {
		found = <-detected
	}
	domainOf := func() string { return or(cleanDomain(a.Domain), found) }

	for {
		var groups []*huh.Group
		var restored *backup.SetupInfo

		// 2. Server and domains.
		switch a.Mode {
		case "restore":
			fields := []huh.Field{
				huh.NewInput().Title("Публичный IP нового сервера").Value(&a.PublicIP).Validate(func(s string) error {
					if net.ParseIP(strings.TrimSpace(s)).To4() == nil {
						return errors.New("нужен IPv4-адрес")
					}
					return nil
				}),
			}
			if len(ips) > 1 {
				opts := []huh.Option[string]{huh.NewOption("все адреса", "")}
				for i, ip := range ips {
					label := ip
					if i == 0 {
						label += "  · основной"
					}
					if isPrivate(ip) {
						label += "  · за NAT"
					}
					opts = append(opts, huh.NewOption(label, ip))
				}
				fields = append(fields,
					huh.NewSelect[string]().Title("IP для VPN").Options(opts...).Value(&a.VPNIP),
					huh.NewSelect[string]().Title("IP для подписок и веб-панели").Options(opts...).Value(&a.SubIP))
			}
			fields = append(fields,
				huh.NewInput().Title("Файл бэкапа (.tar.gz или .age)").
					Placeholder("/root/vynel-migration-….tar.gz").
					Description("Домены, пользователи, ссылки подписок, секретный путь и Telegram подтянутся 1 в 1 из архива").
					Value(&a.Restore).
					Validate(func(s string) error {
						s = strings.TrimSpace(s)
						if s == "" {
							return errors.New("укажите путь к файлу бэкапа")
						}
						if _, err := os.Stat(s); err != nil {
							return errors.New("файла нет по указанному пути")
						}
						return nil
					}),
			)
			groups = append(groups, huh.NewGroup(fields...).Title("Восстановление из бэкапа"))
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Пароль зашифрованного бэкапа (.age)").EchoMode(huh.EchoModePassword).
					Value(&a.BackupPassword).
					Description("Пароль шифрования бэкапов, заданный на старой панели"),
			).Title("Пароль бэкапа").WithHideFunc(func() bool {
				p := strings.TrimSpace(a.Restore)
				if strings.HasSuffix(strings.ToLower(p), ".age") {
					return false
				}
				enc, _ := backup.IsEncrypted(p)
				return !enc
			}))
		case "aio", "panel":
			fields := []huh.Field{
				huh.NewInput().Title("Публичный IP сервера").Value(&a.PublicIP).Validate(func(s string) error {
					if net.ParseIP(strings.TrimSpace(s)).To4() == nil {
						return errors.New("нужен IPv4-адрес")
					}
					return nil
				}),
			}
			if a.Mode == "aio" && len(ips) > 1 {
				opts := []huh.Option[string]{huh.NewOption("все адреса", "")}
				for i, ip := range ips {
					label := ip
					if i == 0 {
						label += "  · основной"
					}
					if isPrivate(ip) {
						label += "  · за NAT"
					}
					opts = append(opts, huh.NewOption(label, ip))
				}
				fields = append(fields,
					huh.NewSelect[string]().Title("IP для VPN").Description("На сервере несколько адресов: VPN и панель можно развести — заблокируют один, второй продолжит работать").
						Options(opts...).Value(&a.VPNIP),
					huh.NewSelect[string]().Title("IP для подписок и веб-панели").Options(opts...).Value(&a.SubIP))
			}
			domainTitle := "Домен сервера"
			domainHelp := "A-запись на этот сервер. На нём VPN, сайт-заглушка, подписки и панель"
			if a.Mode == "panel" {
				domainTitle, domainHelp = "Домен панели и подписок", "A-запись на этот сервер"
			}
			placeholder := "nl.example.com"
			if found != "" {
				placeholder = found
				domainHelp = "Найден домен сервера — Enter оставит его, или введите свой"
			}
			fields = append(fields,
				huh.NewInput().Title(domainTitle).Placeholder(placeholder).Value(&a.Domain).
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" && found != "" {
							return nil
						}
						return validDomain(s)
					}).
					DescriptionFunc(func() string {
						if a.Domain == "" && found != "" {
							return domainHelp
						}
						if m := cache.peek(a.Domain, publicOf(a.VPNIP)); m != "" {
							return m
						}
						return domainHelp
					}, &a.Domain),
				huh.NewInput().Title("Отдельный домен подписок").Placeholder("пусто — тот же домен").Value(&a.SubDomain).
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							if a.Mode == "aio" && a.VPNIP != a.SubIP {
								return errors.New("VPN и панель на разных IP: нужен второй домен (A-запись на IP панели)")
							}
							return nil
						}
						return validDomain(s)
					}).
					DescriptionFunc(func() string {
						if m := cache.peek(a.SubDomain, publicOf(a.SubIP)); m != "" {
							return m
						}
						if a.Mode == "panel" {
							return "Не обязательно: одного домена достаточно. Панель останется на основном домене"
						}
						return "Не обязательно: одного домена достаточно. Панель останется на домене сервера"
					}, &a.SubDomain),
				huh.NewInput().Title("Email для Let's Encrypt").Value(&a.Email).
					PlaceholderFunc(func() string {
						if d := domainOf(); d != "" {
							return "admin@" + d
						}
						return "можно пусто"
					}, a).
					Description("Enter — оставить подсказку. На него Let's Encrypt пишет о проблемах с сертификатами"))
			groups = append(groups, huh.NewGroup(fields...).Title("Сервер и домены").
				Description("Tab / ↓ — следующее поле, Shift+Tab — назад, Enter — дальше"))
		case "migrate":
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Токен переезда со старой панели").Placeholder("vynm1.…").Value(&a.MigrateFrom).
					Description("На старой панели: «Система → Настройки → Бэкап и переезд» или vynel admin migrate start").
					Validate(func(s string) error {
						s = strings.TrimSpace(s)
						if !strings.HasPrefix(s, "vynm1.") || len(s) <= len("vynm1.") {
							return errors.New("токен переезда должен начинаться с vynm1")
						}
						return nil
					}),
			).Title("Переезд со старой панели"))
		case "node", "node-manual":
			a.Manual = a.Mode == "node-manual"
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Токен подключения").Placeholder("vyn1.…").Value(&a.Token).
					Description("Панель → «Ноды» → «Добавить сервер». Одноразовый, действует 24 часа").
					Validate(func(s string) error {
						if !strings.HasPrefix(strings.TrimSpace(s), "vyn1.") {
							return errors.New("токен должен начинаться с vyn1")
						}
						return nil
					}),
			).Title(map[bool]string{true: "VPN-нода (ручная)", false: "VPN-нода"}[a.Manual]))
		}

		// 3. Panel, VPN name, bot.
		if a.Mode == "aio" || a.Mode == "panel" {
			var fields []huh.Field
			if a.Mode == "aio" {
				fields = append(fields,
					huh.NewInput().Title("Код страны (флаг в приложениях)").Placeholder("NL").Value(&a.Country).CharLimit(2).
						Validate(func(s string) error {
							if s != "" && !countryRe.MatchString(s) {
								return errors.New("две латинские буквы, например NL")
							}
							return nil
						}),
					huh.NewInput().Title("Название сервера в приложениях").Value(&a.Name).
						PlaceholderFunc(func() string { return countryName(a.Country) }, &a.Country),
					huh.NewConfirm().Title("Подключать другие серверы (ноды) в будущем?").Description("Откроет порт 9443 для нод").
						Affirmative("Да").Negative("Нет").Value(&nodes))
			}
			advanced := a.SubPath != "" || a.PanelPath != "" || a.Restore != "" || a.UsersFile != ""
			fields = append(fields,
				huh.NewSelect[string]().Title("Вход в панель").Value(&a.LoginMode).
					Options(huh.NewOption("Логин и пароль", "password"),
						huh.NewOption("Без пароля: одноразовая ссылка из бота или vynel admin login-link", "link"),
						huh.NewOption("Только через Telegram (Mini App в боте)", "miniapp")).
					Description("Без пароля его нельзя подобрать; режим меняется потом в панели (Аккаунт)"),
				huh.NewInput().Title("Токен Telegram-бота").Placeholder("от @BotFather, можно потом в панели").Value(&a.BotToken).
					Description("Пользователи из чата, вход без пароля, ночные бэкапы, уведомления").
					Validate(func(s string) error {
						if s != "" && !botRe.MatchString(strings.TrimSpace(s)) {
							return errors.New("токен вида 123456789:AA…")
						}
						if strings.TrimSpace(s) == "" && a.LoginMode == "miniapp" {
							return errors.New("для входа только через Telegram нужен бот")
						}
						return nil
					}),
				huh.NewConfirm().Title("Дополнительные настройки и перенос данных?").
					Description("Свои пути подписок и панели, восстановление из бэкапа или импорт пользователей").
					Affirmative("Настроить").Negative("По умолчанию").Value(&advanced))
			groups = append(groups, huh.NewGroup(fields...).Title("Панель"))
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Логин веб-панели").Value(&a.AdminLogin).
					Description("Пароль сгенерируется сам и будет показан в конце").
					Validate(func(s string) error {
						if !loginRe.MatchString(s) {
							return errors.New("латиница, цифры и _ . - @")
						}
						return nil
					}),
			).Title("Вход по паролю").WithHideFunc(func() bool { return a.LoginMode != "password" }))
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Путь ссылок подписки").Placeholder("/s/").Value(&a.SubPath).
					DescriptionFunc(func() string {
						d := cleanDomain(a.SubDomain)
						if d == "" {
							d = or(domainOf(), "домен")
						}
						return "Ссылки будут вида https://" + d + or(cleanSubPath(a.SubPath), "/s/") + "<токен>. Пусто — /s/, / — корень домена"
					}, a).
					Validate(func(s string) error {
						s = strings.TrimSpace(s)
						if s != "" && s != "/" && !pathRe.MatchString(s) {
							return errors.New("латиница, цифры, _ - и /, например sub, api/v1/client или /")
						}
						return nil
					}),
				huh.NewInput().Title("Секретный путь веб-панели").Placeholder("случайный, например /k9Qm2xT7aB3c/").Value(&a.PanelPath).
					Description("Без него панель не найти. Пусто — случайный (надёжнее)").
					Validate(func(s string) error {
						p := strings.Trim(strings.TrimSpace(s), "/")
						if p == "" {
							return nil
						}
						if !pathRe.MatchString(p) || len(p) < 6 {
							return errors.New("от 6 символов: латиница, цифры, _ -")
						}
						if cleanPath(p) == or(cleanSubPath(a.SubPath), "/s/") {
							return errors.New("совпадает с путём подписок")
						}
						return nil
					}),
				huh.NewInput().Title("Восстановить из бэкапа").Placeholder("путь к .tar.gz или .age, обычно пусто").Value(&a.Restore).
					Validate(func(s string) error {
						if s = strings.TrimSpace(s); s != "" {
							if _, err := os.Stat(s); err != nil {
								return errors.New("файла нет")
							}
						}
						return nil
					}),
				huh.NewInput().Title("Перенести пользователей").Placeholder("путь к users-export.json, обычно пусто").Value(&a.UsersFile).
					Validate(func(s string) error {
						if s = strings.TrimSpace(s); s != "" {
							if _, err := os.Stat(s); err != nil {
								return errors.New("файла нет")
							}
						}
						return nil
					}),
			).Title("Дополнительно и перенос").WithHideFunc(func() bool { return !advanced }))
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Пароль зашифрованного бэкапа (.age)").EchoMode(huh.EchoModePassword).
					Value(&a.BackupPassword).
					Description("Оставьте пустым, чтобы ввести позже в терминале"),
			).Title("Пароль бэкапа").WithHideFunc(func() bool {
				return !strings.HasSuffix(strings.ToLower(strings.TrimSpace(a.Restore)), ".age")
			}))
			groups = append(groups, huh.NewGroup(
				huh.NewSelect[string]().Title("Случайный адрес панели на каждую сессию?").Value(&a.SessionPaths).
					Options(huh.NewOption("Нет, постоянный секретный путь", ""), huh.NewOption("Да", "yes")).
					Description("Да — у панели не будет постоянного адреса: каждая ссылка открывает свой случайный путь,\nвсё остальное на домене — сайт-заглушка").
					Validate(func(v string) error {
						if v == "yes" && cleanSubPath(a.SubPath) == "/" {
							sub := cleanDomain(a.SubDomain)
							shared := sub == "" || sub == domainOf() || (a.Mode == "aio" && a.VPNIP != a.SubIP)
							if shared {
								return errors.New("при ссылках подписки в корне (/) случайный путь на сессию требует отдельного домена подписок")
							}
						}
						return nil
					}),
			).Title("Вход по ссылке").WithHideFunc(func() bool { return a.LoginMode != "link" }))
		}

		// 4. Security: check boxes. A manual node keeps the admin's firewall untouched.
		if a.Mode != "node-manual" {
			keys, password, sshPorts := sshFacts()
			if sec == nil {
				sec = []string{"firewall"}
				if keys && password {
					sec = append(sec, "keys")
				}
			}
			secOpts := []huh.Option[string]{huh.NewOption("Файрвол: открыты только SSH и то, что обслуживает vynel; сканеры портов блокируются", "firewall")}
			switch {
			case keys && password:
				secOpts = append(secOpts, huh.NewOption("SSH только по ключу (пароль выключить) — ключи на сервере есть", "keys"))
			case !keys && password:
				secOpts = append(secOpts, huh.NewOption("SSH только по ключу — недоступно: на сервере нет ключей (ssh-copy-id)", "nokeys"))
			}
			portNow := fmt.Sprint(sshPorts)
			secOpts = append(secOpts, huh.NewOption("Перенести SSH на другой порт вместо "+strings.Trim(portNow, "[]")+" — старый закроется после проверки входа", "port"))
			sec = slices.DeleteFunc(sec, func(v string) bool {
				return !slices.ContainsFunc(secOpts, func(o huh.Option[string]) bool { return o.Value == v })
			})
			groups = append(groups, huh.NewGroup(
				huh.NewMultiSelect[string]().Title("Защита сервера").Description("Пробел или x — отметить, Enter — дальше").
					Options(secOpts...).Value(&sec).Validate(func(v []string) error {
					for _, x := range v {
						if x == "nokeys" {
							return errors.New("сначала добавьте SSH-ключ на сервер (ssh-copy-id root@сервер)")
						}
					}
					return nil
				}),
			).Title("Безопасность"))
			groups = append(groups, huh.NewGroup(
				huh.NewInput().Title("Новый порт SSH").Placeholder("случайный (Enter) или число 1024–65535").
					Value(&a.SSHPort).
					Description("Оставьте пустым или random — выберется случайный порт").
					Validate(func(s string) error {
						s = strings.TrimSpace(s)
						if s == "" || s == "random" {
							return nil
						}
						n, err := strconv.Atoi(s)
						if err != nil || n < 1024 || n > 65535 {
							return errors.New("нужно random или число от 1024 до 65535")
						}
						return nil
					}),
			).Title("Порт SSH").WithHideFunc(func() bool { return !slices.Contains(sec, "port") }))
		} else {
			sec = nil
		}

		if len(groups) > 0 {
			if err := run(groups...); err != nil {
				return nil, err
			}
		}

		if selectedMode == "restore" {
			info, err := backup.InspectSetup(context.Background(), strings.TrimSpace(a.Restore), a.BackupPassword)
			if err != nil {
				_ = run(huh.NewGroup(
					huh.NewNote().Title("Не удалось прочитать бэкап").Next(true).Description(err.Error()),
				))
				a.Mode = "restore"
				continue
			}
			applyBackupSetup(a, info)
			restored = info
		} else if p := strings.TrimSpace(a.Restore); p != "" {
			if info, err := backup.InspectSetup(context.Background(), p, a.BackupPassword); err == nil {
				restored = info
			}
		}

		// 5. Summary — run as its own single-select form after answers are finalized so huh never
		// clips a Note+Confirm pair in small viewports or drops Enter on the final group.
		var action string
		for {
			action = "install"
			title, yesLabel := "Проверьте параметры установки", "Установить"
			switch {
			case a.Mode == "harden":
				title, yesLabel = "Применить защиту сервера?", "Применить"
			case selectedMode == "restore":
				title, yesLabel = "Проверьте параметры восстановления 1 в 1", "Восстановить и запустить"
			case selectedMode == "migrate":
				title, yesLabel = "Проверьте параметры переезда", "Перенести и запустить"
			}
			sum, dnsOK := summaryReport(a, domainOf(), nodes, sec, cache, publicOf, restored)
			opts := []huh.Option[string]{huh.NewOption(yesLabel, "install")}
			if !dnsOK {
				opts = append(opts, huh.NewOption("Перепроверить DNS", "recheck"))
			}
			opts = append(opts,
				huh.NewOption("Изменить ответы", "edit"),
				huh.NewOption("Отмена", "cancel"),
			)
			if err := run(huh.NewGroup(
				huh.NewSelect[string]().Title(title).Description(sum).Value(&action).Options(opts...),
			)); err != nil {
				return nil, err
			}
			if action == "recheck" {
				cache.reset()
				continue
			}
			break
		}
		if action == "edit" {
			if selectedMode == "restore" || selectedMode == "migrate" {
				a.Mode = selectedMode
			}
			continue
		}
		if action != "install" {
			return nil, ErrAborted
		}
		break
	}

	a.Domain, a.SubDomain = domainOf(), cleanDomain(a.SubDomain)
	if a.LoginMode != "link" {
		a.SessionPaths = ""
	}
	if a.Email = strings.TrimSpace(a.Email); a.Email == "" && a.Domain != "" && a.Mode != "node" && a.Mode != "node-manual" && a.Mode != "migrate" {
		a.Email = "admin@" + a.Domain
	}
	a.Country = strings.ToUpper(a.Country)
	if a.Name == "" {
		a.Name = countryName(a.Country)
	}
	if !nodes {
		a.GatewayListen = "127.0.0.1:9443"
	}
	a.Firewall = "off"
	a.SSHKeysOnly = ""
	customPort := strings.TrimSpace(a.SSHPort)
	a.SSHPort = ""
	for _, s := range sec {
		switch s {
		case "firewall":
			a.Firewall = "on"
		case "keys":
			a.SSHKeysOnly = "yes"
		case "port":
			a.SSHPort = or(customPort, "random")
		}
	}
	a.BotToken, a.Restore, a.MigrateFrom, a.UsersFile, a.Token = strings.TrimSpace(a.BotToken), strings.TrimSpace(a.Restore), strings.TrimSpace(a.MigrateFrom), strings.TrimSpace(a.UsersFile), strings.TrimSpace(a.Token)
	a.SubPath, a.PanelPath = cleanSubPath(a.SubPath), cleanPath(a.PanelPath)
	if a.Mode == "migrate" {
		a.Mode = "restore"
	}
	return a, nil
}

func applyBackupSetup(a *Answers, info *backup.SetupInfo) {
	if info == nil {
		return
	}
	a.Mode = info.Mode
	a.Domain = info.Domain
	if info.SubDomain != "" && info.SubDomain != info.Domain {
		a.SubDomain = info.SubDomain
	} else {
		a.SubDomain = ""
	}
	a.Email = info.Email
	if info.NodeName != "" {
		a.Name = info.NodeName
	}
	if info.Country != "" {
		a.Country = info.Country
	}
	if info.AdminLogin != "" {
		a.AdminLogin = info.AdminLogin
	}
	if info.LoginMode != "" {
		a.LoginMode = info.LoginMode
	}
	if info.SessionPaths {
		a.SessionPaths = "yes"
	} else {
		a.SessionPaths = ""
	}
}

func detectBackupCandidate() string {
	var best string
	var bestTime time.Time
	for _, dir := range []string{".", "/root"} {
		for _, pat := range []string{"vynel-migration-*.tar.gz*", "vynel-backup-*.tar.gz*"} {
			matches, _ := filepath.Glob(filepath.Join(dir, pat))
			for _, m := range matches {
				st, err := os.Stat(m)
				if err != nil || st.IsDir() {
					continue
				}
				if best == "" || st.ModTime().After(bestTime) {
					best, bestTime = m, st.ModTime()
				}
			}
		}
	}
	return best
}

func summary(a *Answers, domain string, nodes bool, sec []string, cache *dnsCache, publicOf func(string) string, restored *backup.SetupInfo) string {
	text, _ := summaryReport(a, domain, nodes, sec, cache, publicOf, restored)
	return text
}

func summaryReport(a *Answers, domain string, nodes bool, sec []string, cache *dnsCache, publicOf func(string) string, restored *backup.SetupInfo) (string, bool) {
	var b strings.Builder
	dnsOK := true
	line := func(k, v string) { fmt.Fprintf(&b, "%-12s %s\n", k, v) }
	switch a.Mode {
	case "aio", "panel":
		line("Сервер", a.PublicIP)
		if a.VPNIP != "" || a.SubIP != "" {
			line("IP", "VPN "+or(a.VPNIP, "все")+", панель "+or(a.SubIP, "все"))
		}
		domSt := cache.status(domain, publicOf(a.VPNIP))
		if !domSt.OK {
			dnsOK = false
		}
		line("Домен", domain+"  "+domSt.Message)
		subDom := cleanDomain(a.SubDomain)
		if subDom != "" && subDom != domain {
			subSt := cache.status(subDom, publicOf(a.SubIP))
			if !subSt.OK {
				dnsOK = false
			}
			line("Домен ссылок", subDom+"  "+subSt.Message)
		}
		if a.Mode == "aio" {
			line("В клиентах", or(a.Name, countryName(a.Country))+" "+a.Country)
			if restored == nil || restored.GatewayListen == "" {
				line("Ноды", map[bool]string{true: "можно подключать (порт 9443)", false: "только этот сервер"}[nodes])
			}
		}
		if restored != nil && restored.GatewayListen != "" {
			line("Шлюз нод", restored.GatewayListen)
		}
		if subDom != "" && subDom != domain && (a.Mode == "panel" || a.VPNIP == a.SubIP) {
			line("Домен панели", domain+"  (панель остаётся на нём)")
		}
		subPrefix := cleanSubPath(a.SubPath)
		if subPrefix == "" && restored != nil {
			subPrefix = restored.SubPrefix
		}
		line("Подписки", "https://"+or(subDom, domain)+or(subPrefix, "/s/")+"<токен>")
		switch a.LoginMode {
		case "link":
			line("Панель", "вход по одноразовой ссылке (бот, vynel admin login-link)"+map[bool]string{true: ", адрес случайный на каждую сессию", false: ""}[a.SessionPaths == "yes"])
		case "miniapp":
			line("Панель", "вход только через Telegram (кнопка «Панель» в боте)")
		default:
			if restored != nil {
				line("Панель", "путь "+or(cleanPath(a.PanelPath), or(restored.WebPath, "прежний"))+", логин "+a.AdminLogin+", пароль прежний из бэкапа")
			} else {
				line("Панель", "путь "+or(cleanPath(a.PanelPath), "случайный")+", логин "+a.AdminLogin+", пароль покажем в конце")
			}
		}
		switch {
		case a.BotToken != "":
			line("Бот", "настроен")
		case restored != nil && restored.HasBot:
			line("Бот", "из бэкапа")
		default:
			line("Бот", "потом, в панели")
		}
		if a.Restore != "" {
			if restored != nil {
				line("Бэкап", fmt.Sprintf("%s (пользователей: %d)", a.Restore, restored.Meta.Users))
			} else {
				line("Бэкап", a.Restore)
			}
		}
		if a.UsersFile != "" {
			line("Пользователи", a.UsersFile)
		}
	case "migrate":
		line("Токен", trim(strings.TrimSpace(a.MigrateFrom), 28))
		line("Режим", "переезд со старой панели по токену (1 в 1)")
	case "node", "node-manual":
		line("Токен", trim(a.Token, 24))
		if a.Manual {
			line("Режим", "ручная нода: nginx и сеть не настраиваются")
		}
	}
	var s []string
	for _, x := range sec {
		label := map[string]string{"firewall": "файрвол", "keys": "SSH по ключу", "port": "SSH на другой порт"}[x]
		if x == "port" && strings.TrimSpace(a.SSHPort) != "" && strings.TrimSpace(a.SSHPort) != "random" {
			label = "SSH на порт " + strings.TrimSpace(a.SSHPort)
		}
		s = append(s, label)
	}
	line("Защита", or(strings.Join(s, ", "), map[bool]string{true: "не трогаем (ручная нода)", false: "ничего"}[a.Manual]))
	return b.String(), dnsOK
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// Shell writes the answers as shell assignments the script sources. Values are single-quoted
// and stripped of line breaks so each assignment always fits on a single line.
func (a *Answers) Shell(w io.Writer) error {
	q := func(s string) string {
		s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	vals := map[string]string{
		"MODE": a.Mode, "DOMAIN": a.Domain, "SUB_DOMAIN": a.SubDomain, "EMAIL": a.Email, "NAME": a.Name, "COUNTRY": a.Country,
		"PUBLIC_IP": a.PublicIP, "VPN_IP": a.VPNIP, "SUB_IP": a.SubIP, "GATEWAY_LISTEN": a.GatewayListen,
		"ADMIN_LOGIN": a.AdminLogin, "BOT_TOKEN": a.BotToken, "RESTORE": a.Restore, "MIGRATE_FROM": a.MigrateFrom, "USERS_FILE": a.UsersFile, "TOKEN": a.Token,
		"BACKUP_PASSWORD": a.BackupPassword,
		"FIREWALL":        a.Firewall, "SSH_KEYS_ONLY": a.SSHKeysOnly, "SSH_PORT": a.SSHPort, "PURGE": "0",
		"MANUAL":   map[bool]string{true: "1", false: "0"}[a.Manual],
		"SUB_PATH": a.SubPath, "PANEL_PATH": a.PanelPath, "LOGIN_MODE": a.LoginMode, "SESSION_PATHS": a.SessionPaths,
	}
	if a.Purge {
		vals["PURGE"] = "1"
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, err := fmt.Fprintf(w, "%s=%s\n", k, q(vals[k])); err != nil {
			return err
		}
	}
	return nil
}
