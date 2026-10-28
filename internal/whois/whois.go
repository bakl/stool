// Package whois looks up basic registration info (netname / mnt-by) for an
// IP address via the classic WHOIS protocol (port 43), following the IANA
// referral to the responsible regional registry, and caches results
// forever in ~/.config/stool/whois_cache.json — this data essentially never
// changes for a given IP, and re-querying on every render/resolve would be
// wasteful and slow.
package whois

import (
	"github.com/bakl/stool/internal/atomicfile"
	"github.com/bakl/stool/internal/cfgdir"

	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Info holds the fields we care about from a WHOIS record. MntBy is a RPSL
// attribute (RIPE/APNIC/LACNIC/AFRINIC) and is simply empty for ARIN
// (American) allocations, which don't use it.
type Info struct {
	NetName string `json:"netName,omitempty"`
	MntBy   string `json:"mntBy,omitempty"`
}

var (
	mu     sync.Mutex
	cache  map[string]Info
	loaded bool
)

func cachePath() (string, error) {
	base, err := cfgdir.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "whois_cache.json"), nil
}

func ensureLoaded() {
	if loaded {
		return
	}
	loaded = true
	cache = map[string]Info{}
	path, err := cachePath()
	if err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &cache)
}

// Empty reports whether no useful field was ever found for this IP.
func (i Info) Empty() bool {
	return i.NetName == "" && i.MntBy == ""
}

// Get returns the cached info for ip, if any, without performing a network
// lookup. An entirely empty cached entry (e.g. one written by an older
// version of stool that cached failed lookups) is treated as "not cached"
// so it naturally gets retried instead of being stuck blank forever.
func Get(ip string) (Info, bool) {
	mu.Lock()
	defer mu.Unlock()
	ensureLoaded()
	info, ok := cache[ip]
	if ok && info.Empty() {
		return info, false
	}
	return info, ok
}

func set(ip string, info Info) {
	mu.Lock()
	ensureLoaded()
	cache[ip] = info
	data, _ := json.MarshalIndent(cache, "", "  ")
	mu.Unlock()

	path, err := cachePath()
	if err != nil {
		return
	}
	_ = atomicfile.WriteFile(path, data, 0o644, 0o755)
}

// Lookup returns the cached info for ip if present, otherwise performs a
// live WHOIS query. Only successful lookups are cached (forever) — a
// failed attempt (network hiccup, server down, blocked port) is *not*
// cached, so it gets retried the next time this IP comes up rather than
// being stuck showing nothing forever.
//
// Non-public addresses (loopback, private, link-local) are never queried:
// registries know nothing about them.
func Lookup(ip string) (Info, error) {
	if parsed := net.ParseIP(ip); parsed != nil && !isPublic(parsed) {
		return Info{}, nil
	}
	if info, ok := Get(ip); ok {
		return info, nil
	}
	info, err := query(ip)
	if err == nil {
		set(ip, info)
	}
	return info, err
}

func isPublic(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

const dialTimeout = 6 * time.Second

func query(ip string) (Info, error) {
	text, err := queryServerRetry("whois.iana.org", ip)
	if err != nil {
		return Info{}, err
	}

	referServer := extractField(text, "refer")
	if referServer == "" {
		referServer = extractField(text, "whois")
	}
	if referServer == "" {
		// No referral found (rare); fall back to whatever IANA returned.
		return parseInfo(text), nil
	}

	text2, err := queryServerRetry(referServer, ip)
	if err != nil {
		// Referral server unreachable. Fall back to whatever IANA's own
		// response had — but propagate the error so the caller doesn't
		// cache this as a permanent "nothing found" for the IP.
		return parseInfo(text), err
	}
	return parseInfo(text2), nil
}

// queryServerRetry retries a couple of times with backoff — a single
// dropped/slow connection (or a registry that's momentarily rate-limiting
// us) shouldn't blank out the whole lookup.
func queryServerRetry(server, ip string) (string, error) {
	var text string
	var err error
	for _, delay := range []time.Duration{0, 400 * time.Millisecond, 1200 * time.Millisecond} {
		if delay > 0 {
			time.Sleep(delay)
		}
		text, err = queryServer(server, ip)
		if err == nil {
			return text, nil
		}
	}
	return text, err
}

func queryServer(server, ip string) (string, error) {
	conn, err := net.DialTimeout("tcp", server+":43", dialTimeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(dialTimeout))

	if _, err := conn.Write([]byte(ip + "\r\n")); err != nil {
		return "", err
	}
	data, err := io.ReadAll(conn)
	if err != nil && len(data) == 0 {
		return "", err
	}
	return string(data), nil
}

func extractField(text, key string) string {
	prefix := strings.ToLower(key) + ":"
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(l), prefix) {
			return strings.TrimSpace(l[len(prefix):])
		}
	}
	return ""
}

func parseInfo(text string) Info {
	var info Info
	var mntBys []string
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		lower := strings.ToLower(l)
		switch {
		case info.NetName == "" && strings.HasPrefix(lower, "netname:"):
			info.NetName = strings.TrimSpace(l[len("netname:"):])
		case strings.HasPrefix(lower, "mnt-by:"):
			v := strings.TrimSpace(l[len("mnt-by:"):])
			if v != "" && !seen[v] {
				seen[v] = true
				mntBys = append(mntBys, v)
			}
		}
	}
	info.MntBy = strings.Join(mntBys, ", ")
	return info
}
