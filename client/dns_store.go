package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed dns-seed.json
var embeddedDNSSeed []byte

var dohProviders = []string{
	"https://cloudflare-dns.com/dns-query", "https://dns.google/dns-query",
	"https://cubedns.com/dns-query", "https://94.140.15.16/dns-query", "https://94.140.15.15/dns-query",
	"https://dns.kernel-error.de/dns-query", "https://adfreedns.top/dns-query", "https://dns.artikel10.org/dns-query",
	"https://frd4wvnobp.cloudflare-gateway.com/dns-query", "https://dnsbunker.org/dns-query", "https://dus01.dnscry.pt/dns-query",
	"https://94.140.14.14/dns-query", "https://ams02.dnscry.pt/dns-query", "https://185.222.222.222/dns-query",
	"https://max.rethinkdns.com/dns-query", "https://doh.sb/dns-query", "https://de-fra.doh.sb/dns-query",
	"https://dns.vault81.de/dns-query", "https://ad.tzockt.beer/dns-query", "https://dns.redvau.lt/dns-query",
	"https://dns.crystalyx.net/dns-query", "https://fra02.dnscry.pt/dns-query",
}

// A domain manifest is not fabricated IP data. Validated DNS answers are saved
// on disk and refreshed THROUGH THE RELAY, including while local DNS is blocked.
var seedDomains = strings.Fields(`
google.com www.google.com youtube.com www.youtube.com m.youtube.com youtubei.googleapis.com
youtube.googleapis.com i.ytimg.com s.ytimg.com yt3.ggpht.com www.gstatic.com fonts.gstatic.com
fonts.googleapis.com accounts.google.com drive.google.com docs.google.com mail.google.com
meet.google.com calendar.google.com translate.google.com maps.google.com play.google.com
photos.google.com news.google.com storage.googleapis.com www.googleapis.com dns.google
script.google.com script.googleusercontent.com cloudflare-dns.com cloudflare.com
web.whatsapp.com whatsapp.com www.whatsapp.com static.whatsapp.net mmg.whatsapp.net
telegram.org web.telegram.org t.me desktop.telegram.org api.telegram.org
x.com www.x.com twitter.com api.x.com api.twitter.com abs.twimg.com pbs.twimg.com video.twimg.com t.co
facebook.com www.facebook.com m.facebook.com static.xx.fbcdn.net connect.facebook.net
instagram.com www.instagram.com i.instagram.com threads.net www.threads.net
messenger.com www.messenger.com signal.org www.signal.org
github.com api.github.com gist.github.com raw.githubusercontent.com objects.githubusercontent.com
github.githubassets.com avatars.githubusercontent.com codeload.github.com gitlab.com bitbucket.org
stackoverflow.com stackexchange.com superuser.com serverfault.com askubuntu.com
openai.com chatgpt.com auth.openai.com api.openai.com cdn.oaistatic.com persistent.oaistatic.com
oaiusercontent.com grok.com x.ai api.x.ai gemini.google.com aistudio.google.com
claude.ai anthropic.com api.anthropic.com perplexity.ai poe.com huggingface.co replicate.com
reddit.com www.reddit.com old.reddit.com oauth.reddit.com i.redd.it v.redd.it redditstatic.com
wikipedia.org en.wikipedia.org upload.wikimedia.org wikimedia.org archive.org web.archive.org
amazon.com www.amazon.com aws.amazon.com console.aws.amazon.com amazonaws.com
microsoft.com www.microsoft.com login.live.com login.microsoftonline.com outlook.com outlook.live.com
office.com office365.com live.com onedrive.live.com teams.microsoft.com bing.com www.bing.com
copilot.microsoft.com azure.com learn.microsoft.com visualstudio.com code.visualstudio.com
apple.com www.apple.com icloud.com developer.apple.com apps.apple.com support.apple.com
netflix.com www.netflix.com nflxvideo.net spotify.com open.spotify.com accounts.spotify.com
soundcloud.com music.youtube.com music.apple.com bandcamp.com deezer.com
twitch.tv www.twitch.tv clips.twitch.tv vimeo.com dailymotion.com kick.com
tiktok.com www.tiktok.com pinterest.com www.pinterest.com snap.com snapchat.com
discord.com discord.gg gateway.discord.gg cdn.discordapp.com discordapp.com slack.com zoom.us
dropbox.com dropboxapi.com dropboxusercontent.com box.com mega.nz mediafire.com wetransfer.com
notion.so notion.site trello.com atlassian.com jira.com asana.com figma.com canva.com miro.com
medium.com substack.com wordpress.com blogger.com tumblr.com quora.com linkedin.com
bbc.com bbc.co.uk edition.cnn.com cnn.com reuters.com apnews.com theguardian.com
nytimes.com washingtonpost.com wsj.com bloomberg.com npr.org cnbc.com abcnews.go.com
nbcnews.com cbsnews.com foxnews.com politico.com axios.com theatlantic.com time.com
economist.com ft.com forbes.com businessinsider.com usatoday.com latimes.com
dw.com france24.com rfi.fr voanews.com rferl.org rferl.org radiofarda.com iranintl.com
aljazeera.com euronews.com politico.eu spiegel.de lemonde.fr elpais.com
cia.gov fbi.gov state.gov usa.gov nasa.gov noaa.gov nih.gov cdc.gov loc.gov congress.gov
whitehouse.gov senate.gov house.gov justice.gov un.org who.int amnesty.org hrw.org
eff.org aclu.org freedomhouse.org rsf.org cpj.org accessnow.org ooni.org torproject.org
python.org pypi.org files.pythonhosted.org docs.python.org nodejs.org npmjs.com registry.npmjs.org
go.dev proxy.golang.org sum.golang.org pkg.go.dev rust-lang.org crates.io static.crates.io
docker.com hub.docker.com registry-1.docker.io download.docker.com kubernetes.io
debian.org ubuntu.com archive.ubuntu.com packages.debian.org kernel.org linux.org
mozilla.org firefox.com addons.mozilla.org download.mozilla.org chrome.google.com
chromium.org developer.chrome.com web.dev w3.org developer.mozilla.org w3schools.com
cloudflarestatus.com developers.cloudflare.com workers.dev pages.dev vercel.com netlify.com
render.com fly.io railway.app supabase.com firebase.google.com firebaseapp.com
digitalocean.com linode.com vultr.com hetzner.com ovhcloud.com oracle.com ibm.com
salesforce.com adobe.com adobe.io get.adobe.com creativecloud.adobe.com autodesk.com
udemy.com coursera.org edx.org khanacademy.org mit.edu ocw.mit.edu stanford.edu harvard.edu
berkeley.edu caltech.edu yale.edu princeton.edu cornell.edu cmu.edu duolingo.com brilliant.org
chess.com lichess.org steampowered.com store.steampowered.com steamcommunity.com epicgames.com
ea.com ubisoft.com roblox.com minecraft.net xbox.com playstation.com nintendo.com
speedtest.net fast.com ipinfo.io api.ipify.org icanhazip.com ifconfig.me
duckduckgo.com search.brave.com brave.com startpage.com yahoo.com search.yahoo.com
ebay.com etsy.com walmart.com target.com bestbuy.com costco.com homedepot.com ikea.com
booking.com airbnb.com tripadvisor.com expedia.com agoda.com hotels.com kayak.com
paypal.com stripe.com wise.com revolut.com coinbase.com kraken.com coingecko.com coinmarketcap.com
imdb.com rottentomatoes.com fandom.com goodreads.com stackblitz.com codesandbox.io replit.com
observablehq.com kaggle.com arxiv.org nature.com science.org sciencedirect.com scholar.google.com
`)

type storedDNSRecord struct {
	Host    string    `json:"host"`
	IPs     []string  `json:"ips"`
	Updated time.Time `json:"updated"`
	Expires time.Time `json:"expires"`
	Source  string    `json:"source"`
}
type dnsStore struct {
	mu               sync.RWMutex
	saveMu           sync.Mutex
	saveTimer        *time.Timer
	inflight         map[string]*dnsLookup
	records          map[string]storedDNSRecord
	path             string
	refreshing       atomic.Bool
	refreshCancel    context.CancelFunc
	refreshDone      chan struct{}
	restricted       atomic.Bool
	lastRefresh      atomic.Value
	lastRefreshOK    atomic.Bool
	saveError        atomic.Value
	udp              net.PacketConn
	tcp              net.Listener
	lookupRemote     func(context.Context, string) ([]net.IP, error)
	lookupWireRemote func(context.Context, []byte) ([]byte, error)
	cacheHits        atomic.Uint64
	remoteQueries    atomic.Uint64
	remoteFailures   atomic.Uint64
	lastSource       atomic.Value
	lastError        atomic.Value
	listenNotice     string
	listenError      string
	listenRequested  string
}

type dnsLookup struct {
	done chan struct{}
	ips  []net.IP
	wire []byte
	err  error
}

func newDNSStore(path string) *dnsStore {
	d := &dnsStore{path: path, records: map[string]storedDNSRecord{}}
	d.restricted.Store(true)
	d.lastRefresh.Store("")
	d.saveError.Store("")
	d.lastSource.Store("No DNS lookup yet")
	d.lastError.Store("")
	var seed []storedDNSRecord
	if json.Unmarshal(embeddedDNSSeed, &seed) == nil {
		for _, r := range seed {
			d.addRecord(r)
		}
	}
	if b, err := os.ReadFile(path); err == nil {
		var records []storedDNSRecord
		if json.Unmarshal(b, &records) == nil {
			for _, r := range records {
				d.addRecord(r)
			}
		}
	}
	return d
}
func globalDNSHost(host string) bool {
	host = normalizeHost(host)
	if len(host) <= 2 || len(host) > 253 || !strings.Contains(host, ".") || strings.HasSuffix(host, ".ir") || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
func publicDNSIP(ip net.IP) bool {
	return ip != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !isISPBlockIP(ip)
}
func isISPBlockIP(ip net.IP) bool {
	for _, n := range blockPageCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
func (d *dnsStore) addRecord(r storedDNSRecord) bool {
	r.Host = normalizeHost(r.Host)
	if !globalDNSHost(r.Host) {
		return false
	}
	seen := map[string]bool{}
	valid := []string{}
	for _, s := range r.IPs {
		ip := net.ParseIP(s)
		if publicDNSIP(ip) && !seen[ip.String()] {
			valid = append(valid, ip.String())
			seen[ip.String()] = true
		}
	}
	if len(valid) == 0 {
		return false
	}
	r.IPs = valid
	if r.Updated.IsZero() {
		r.Updated = time.Now().UTC()
	}
	if r.Expires.IsZero() {
		r.Expires = r.Updated.Add(5 * time.Minute)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.records) >= 10000 {
		if _, ok := d.records[r.Host]; !ok {
			return false
		}
	}
	d.records[r.Host] = r
	return true
}
func (d *dnsStore) put(host string, ips []net.IP, source string) {
	values := []string{}
	for _, ip := range ips {
		values = append(values, ip.String())
	}
	d.addRecord(storedDNSRecord{Host: host, IPs: values, Source: source})
}
func (d *dnsStore) lookup(host string, allowStale bool) ([]net.IP, bool) {
	if d == nil {
		return nil, false
	}
	d.mu.RLock()
	r, ok := d.records[normalizeHost(host)]
	d.mu.RUnlock()
	if !ok || (!allowStale && time.Now().After(r.Expires)) {
		return nil, false
	}
	ips := []net.IP{}
	for _, s := range r.IPs {
		if ip := net.ParseIP(s); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips, len(ips) > 0
}
func (d *dnsStore) snapshot() []storedDNSRecord {
	d.mu.RLock()
	out := make([]storedDNSRecord, 0, len(d.records))
	for _, r := range d.records {
		r.IPs = append([]string(nil), r.IPs...)
		out = append(out, r)
	}
	d.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}
func (d *dnsStore) save() (err error) {
	d.saveMu.Lock()
	defer d.saveMu.Unlock()
	if d.saveTimer != nil {
		d.saveTimer.Stop()
		d.saveTimer = nil
	}
	defer func() {
		if err != nil {
			d.saveError.Store(err.Error())
		} else {
			d.saveError.Store("")
		}
	}()
	data, err := json.MarshalIndent(d.snapshot(), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(d.path, data, 0600)
}

func (d *dnsStore) scheduleSave() {
	d.saveMu.Lock()
	defer d.saveMu.Unlock()
	if d.saveTimer == nil {
		d.saveTimer = time.AfterFunc(time.Second, func() { _ = d.save() })
	}
}

func copyDNSIPs(ips []net.IP) []net.IP {
	out := make([]net.IP, len(ips))
	for i, ip := range ips {
		out[i] = append(net.IP(nil), ip...)
	}
	return out
}
func (d *dnsStore) importJSON(data []byte) (int, error) {
	var records []storedDNSRecord
	if err := json.Unmarshal(data, &records); err != nil {
		var single storedDNSRecord
		if json.Unmarshal(data, &single) == nil && single.Host != "" {
			records = []storedDNSRecord{single}
		} else {
			var pairs map[string][]string
			if err = json.Unmarshal(data, &pairs); err != nil {
				return 0, errors.New("import {host, ips}, an array of records, or a JSON object mapping domain names to IP arrays")
			}
			for host, ips := range pairs {
				records = append(records, storedDNSRecord{Host: host, IPs: ips, Source: "import"})
			}
		}
	}
	// Windows and browser exports can contain a separate row per address or
	// address family. Combine one import's rows before replacing the cache.
	merged := make(map[string]storedDNSRecord)
	for _, r := range records {
		r.Host = normalizeHost(r.Host)
		if r.Source == "" {
			r.Source = "import"
		}
		if previous, ok := merged[r.Host]; ok {
			r.IPs = append(append([]string(nil), previous.IPs...), r.IPs...)
		}
		merged[r.Host] = r
	}
	n := 0
	for _, r := range merged {
		if d.addRecord(r) {
			n++
		}
	}
	return n, d.save()
}
func (d *dnsStore) resolve(ctx context.Context, host string) ([]net.IP, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !globalDNSHost(host) {
		return nil, errors.New("mini DNS accepts global domain names only")
	}
	// Expired saved answers remain immediately useful during restrictions.
	// Background refresh must not stall every cached DNS query behind the relay.
	if ips, ok := d.lookup(host, d.restricted.Load()); ok {
		d.cacheHits.Add(1)
		d.lastSource.Store("persistent DNS cache")
		return ips, nil
	}
	if ips, err := d.refreshHost(ctx, host); err == nil {
		return ips, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ips, ok := d.lookup(host, true); ok {
		d.cacheHits.Add(1)
		d.lastSource.Store("persistent DNS cache (stale; relay lookup failed)")
		return ips, nil
	}
	return nil, fmt.Errorf("no saved DNS answer for %s; configure the Apps Script relay to refresh it", host)
}
func (d *dnsStore) refreshHost(ctx context.Context, host string) ([]net.IP, error) {
	host = normalizeHost(host)
	if !globalDNSHost(host) {
		return nil, errors.New("mini DNS accepts global domain names only")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.lookupRemote == nil {
		return nil, errors.New("Apps Script DNS relay is not configured")
	}
	var flight *dnsLookup
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d.mu.Lock()
		if active := d.inflight[host]; active != nil {
			d.mu.Unlock()
			select {
			case <-active.done:
				// The first caller owns its request context. If that caller
				// leaves, surviving callers elect another lookup instead of
				// inheriting its cancellation. Ordinary failures stay shared.
				if ctx.Err() == nil && (errors.Is(active.err, context.Canceled) || errors.Is(active.err, context.DeadlineExceeded)) {
					continue
				}
				return copyDNSIPs(active.ips), active.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		flight = &dnsLookup{done: make(chan struct{})}
		if d.inflight == nil {
			d.inflight = map[string]*dnsLookup{}
		}
		d.inflight[host] = flight
		d.mu.Unlock()
		break
	}
	defer func() { d.mu.Lock(); delete(d.inflight, host); close(flight.done); d.mu.Unlock() }()
	d.remoteQueries.Add(1)
	ips, err := d.lookupRemote(ctx, host)
	if err != nil {
		if ctx.Err() == nil {
			d.remoteFailures.Add(1)
			d.lastError.Store(safeErrorMessage(err))
		}
		flight.err = err
		return nil, err
	}
	valid := []net.IP{}
	for _, ip := range ips {
		if publicDNSIP(ip) {
			valid = append(valid, ip)
		}
	}
	if len(valid) == 0 {
		d.remoteFailures.Add(1)
		d.lastError.Store(errNoRecords.Error())
		flight.err = errNoRecords
		return nil, errNoRecords
	}
	d.cacheDNSFamily(host, 1, valid)
	d.lastSource.Store("Apps Script -> Worker -> DoH")
	d.lastError.Store("")
	flight.ips = copyDNSIPs(valid)
	d.scheduleSave()
	return copyDNSIPs(valid), nil
}
func (d *dnsStore) refresh(ctx context.Context) bool {
	d.mu.Lock()
	if !d.refreshing.CompareAndSwap(false, true) {
		d.mu.Unlock()
		return false
	}
	ctx, cancelRefresh := context.WithCancel(ctx)
	d.lastRefreshOK.Store(false)
	done := make(chan struct{})
	d.refreshCancel, d.refreshDone = cancelRefresh, done
	d.mu.Unlock()
	go func() {
		defer func() {
			cancelRefresh()
			d.mu.Lock()
			d.refreshCancel, d.refreshDone = nil, nil
			d.mu.Unlock()
			d.refreshing.Store(false)
			close(done)
		}()
		jobs := make(chan string)
		var wg sync.WaitGroup
		var updated atomic.Int64
		var failures atomic.Int64
		var totalFailures atomic.Int64
		var unavailable atomic.Bool
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for host := range jobs {
					if _, ok := d.lookup(host, false); ok {
						continue
					}
					if ctx.Err() != nil {
						return
					}
					c, cancelLookup := context.WithTimeout(ctx, 25*time.Second)
					_, err := d.refreshHost(c, host)
					cancelLookup()
					if err == nil {
						updated.Add(1)
						failures.Store(0)
					} else if ctx.Err() == nil {
						totalFailures.Add(1)
						if failures.Add(1) >= 8 {
							unavailable.Store(true)
							cancelRefresh()
						}
					}
				}
			}()
		}
	feed:
		for _, host := range seedDomains {
			select {
			case jobs <- host:
			case <-ctx.Done():
				break feed
			}
		}
		close(jobs)
		wg.Wait()
		saveErr := d.save()
		d.lastRefreshOK.Store(ctx.Err() == nil && totalFailures.Load() == 0 && saveErr == nil)
		message := fmt.Sprintf("%s: %d domains refreshed", time.Now().Format(time.RFC3339), updated.Load())
		if unavailable.Load() {
			message += "; paused after repeated relay failures — check relay settings before retrying"
		} else if ctx.Err() != nil {
			message += "; canceled"
		} else if totalFailures.Load() > 0 {
			message += fmt.Sprintf("; %d lookups failed", totalFailures.Load())
		}
		d.lastRefresh.Store(message)
	}()
	return true
}

func (d *dnsStore) freshRecordCount() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	n, now := 0, time.Now()
	for _, record := range d.records {
		if record.Expires.After(now) {
			n++
		}
	}
	return n
}
func (d *dnsStore) stopRefresh(ctx context.Context) error {
	d.mu.RLock()
	cancel, done := d.refreshCancel, d.refreshDone
	d.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func dnsWireQuery(ctx context.Context, endpoint, host string, transport http.RoundTripper) ([]net.IP, error) {
	q, err := buildDNSQuery(host)
	if err != nil {
		return nil, err
	}
	raw, err := dnsWireExchange(ctx, endpoint, q, transport)
	if err != nil {
		return nil, err
	}
	if raw[3]&15 != 0 {
		return nil, fmt.Errorf("DoH DNS response code %d", raw[3]&15)
	}
	ips, err := parseDNSAnswerIPs(raw)
	if err != nil {
		return nil, err
	}
	valid := []net.IP{}
	for _, ip := range ips {
		if publicDNSIP(ip) {
			valid = append(valid, ip)
		}
	}
	if len(valid) == 0 {
		return nil, errNoRecords
	}
	return valid, nil
}

func dnsWireExchange(ctx context.Context, endpoint string, q []byte, transport http.RoundTripper) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(q))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/dns-message")
	r.Header.Set("Accept", "application/dns-message")
	c := &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("DoH HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil {
		return nil, err
	}
	if validateDNSReply(q, raw) != nil {
		return nil, errors.New("invalid DoH response")
	}
	return raw, nil
}

// Real loopback UDP and TCP DNS. An absent cache entry is SERVFAIL, never a
// fabricated address. Resolution is relayed; no direct DNS fallback occurs.
func (d *dnsStore) startServer(ctx context.Context, address string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || !isLoopback(host) {
		return errors.New("DNS listener must be loopback")
	}
	udp, err := net.ListenPacket("udp", address)
	if err != nil {
		return err
	}
	// Port zero must select one shared port, rather than a different random
	// UDP and TCP port. Both protocols belong to the same DNS endpoint.
	tcpAddress := address
	if _, port, _ := net.SplitHostPort(address); port == "0" {
		tcpAddress = udp.LocalAddr().String()
	}
	tcp, err := net.Listen("tcp", tcpAddress)
	if err != nil {
		udp.Close()
		return err
	}
	d.mu.Lock()
	if d.udp != nil || d.tcp != nil {
		d.mu.Unlock()
		udp.Close()
		tcp.Close()
		return errors.New("mini DNS listener is already running")
	}
	d.udp, d.tcp = udp, tcp
	d.mu.Unlock()
	go func() {
		<-ctx.Done()
		udp.Close()
		tcp.Close()
		d.mu.Lock()
		if d.udp == udp {
			d.udp, d.tcp = nil, nil
		}
		d.mu.Unlock()
	}()
	slots := make(chan struct{}, 32)
	go func() {
		for {
			buf := make([]byte, 4096)
			n, addr, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				go func(q []byte, a net.Addr) {
					defer func() { <-slots }()
					c, cancel := context.WithTimeout(ctx, 8*time.Second)
					defer cancel()
					_, _ = udp.WriteTo(d.answer(c, q), a)
				}(buf[:n], addr)
			default:
			}
		}
	}()
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				go func() {
					defer func() { <-slots }()
					defer conn.Close()
					stopConn := context.AfterFunc(ctx, func() { _ = conn.Close() })
					defer stopConn()
					for {
						_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
						var size [2]byte
						if _, err := io.ReadFull(conn, size[:]); err != nil {
							return
						}
						n := int(binary.BigEndian.Uint16(size[:]))
						if n < 12 || n > 4096 {
							return
						}
						q := make([]byte, n)
						if _, err := io.ReadFull(conn, q); err != nil {
							return
						}
						c, cancel := context.WithTimeout(ctx, 8*time.Second)
						a := d.answerWithLimit(c, q, 65535)
						cancel()
						binary.BigEndian.PutUint16(size[:], uint16(len(a)))
						if _, err := conn.Write(append(size[:], a...)); err != nil {
							return
						}
					}
				}()
			default:
				conn.Close()
			}
		}
	}()
	return nil
}
func (d *dnsStore) listenerStatus() (string, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.udp == nil || d.tcp == nil {
		return "", false
	}
	return d.tcp.Addr().String(), true
}
func (d *dnsStore) answer(ctx context.Context, q []byte) []byte {
	return d.answerWithLimit(ctx, q, 512)
}

func (d *dnsStore) answerWithLimit(ctx context.Context, q []byte, maxBytes int) []byte {
	if len(q) < 12 {
		return nil
	}
	out := append([]byte(nil), q[:12]...)
	out[2] = 0x80 | q[2]&0x79 // QR plus the request's opcode and RD bit.
	out[3] = 0x80
	binary.BigEndian.PutUint16(out[4:], 0)
	binary.BigEndian.PutUint16(out[6:], 0)
	binary.BigEndian.PutUint16(out[8:], 0)
	binary.BigEndian.PutUint16(out[10:], 0)
	if binary.BigEndian.Uint16(q[4:6]) != 1 || q[2]&0x80 != 0 {
		out[3] = 0x81
		binary.BigEndian.PutUint16(out[4:], 0)
		return out
	}
	if q[2]&0x78 != 0 {
		out[3] = 0x84
		return out
	}
	pos := 12
	labels := []string{}
	for {
		if pos >= len(q) {
			out[3] = 0x81
			return out
		}
		n := int(q[pos])
		pos++
		if n == 0 {
			break
		}
		if n > 63 || pos+n > len(q) || pos+n-12 > 254 {
			out[3] = 0x81
			return out
		}
		label := string(q[pos : pos+n])
		if strings.ContainsAny(label, ".\x00") {
			out[3] = 0x81
			return out
		}
		labels = append(labels, label)
		pos += n
	}
	if pos+4 > len(q) {
		out[3] = 0x81
		return out
	}
	typ := binary.BigEndian.Uint16(q[pos:])
	class := binary.BigEndian.Uint16(q[pos+2:])
	out = append(out, q[12:pos+4]...)
	binary.BigEndian.PutUint16(out[4:], 1)
	if class != 1 || (typ != 1 && typ != 28) {
		return out
	}
	host := strings.Join(labels, ".")
	if !globalDNSHost(host) {
		out[3] = 0x85
		return out
	}
	if d.lookupWireRemote != nil {
		cached, _ := d.lookup(host, d.restricted.Load())
		if !dnsHasFamily(cached, typ) {
			answer, err := d.exchangeDNSQuestion(ctx, q, host, typ)
			if err != nil {
				out[3] = 0x82
				return out
			}
			if len(answer) > maxBytes {
				// Preserve the validated response code; UDP clients can retry
				// over TCP for the complete answer/authority sections.
				out[2] |= 2
				out[3] = answer[3]
				return out
			}
			return answer
		}
	}
	ips, err := d.resolve(ctx, host)
	if err != nil {
		out[3] = 0x82
		return out
	}
	count := uint16(0)
	for _, ip := range ips {
		var addr []byte
		if typ == 1 {
			addr = ip.To4()
		} else if ip.To4() == nil {
			addr = ip.To16()
		}
		if addr == nil {
			continue
		}
		rr := []byte{0xc0, 0x0c, 0, byte(typ), 0, 1, 0, 0, 0, 60, 0, byte(len(addr))}
		if len(out)+len(rr)+len(addr) > maxBytes {
			out[2] |= 2 // TC: UDP clients can retry over TCP for the whole set.
			break
		}
		out = append(out, rr...)
		out = append(out, addr...)
		count++
	}
	binary.BigEndian.PutUint16(out[6:], count)
	return out
}
