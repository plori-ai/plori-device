package cookieimport

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // Chrome cookie key derivation uses PBKDF2-HMAC-SHA1.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"golang.org/x/net/publicsuffix"
)

// Profile is one Chrome profile. ID is its directory name ("Default", "Profile 3"), unique
// where display names are not; Account is the Google account signed in to it, if any.
type Profile struct {
	Name      string
	Directory string
	ID        string
	Account   string
	LastUsed  bool
}
type Site struct {
	Name      string
	Count     int
	Sensitive bool
	Category  string
}
type SiteResult struct {
	Site     string
	Imported int
	Skipped  map[string]int
}
type Result struct{ Sites []SiteResult }

// Destination implementations must not log cookie values or protocol messages.
type Destination interface {
	SetCookies(context.Context, []*network.CookieParam) error
}

// CDPDestination requires a local session without a debug logger.
type CDPDestination struct{ Session cdp.Session }

func (d CDPDestination) SetCookies(ctx context.Context, cookies []*network.CookieParam) error {
	_, err := cdp.Call(ctx, d.Session, storage.SetCookies, storage.SetCookiesParams{Cookies: cookies})
	return err
}

var ErrKeyNotFound = errors.New("no Chrome cookie key in the Keychain")
var ErrKeyDenied = errors.New("chrome Safe Storage access denied or unavailable")
var ErrLinuxKeyring = errors.New("linux keyring encrypted cookies are not supported")
var ErrNoAccess = errors.New("the operating system denied access to Chrome's files")
var ErrSnapshot = errors.New("cannot read a consistent cookie database copy; close Chrome and try again")
var ErrUnsupported = errors.New("browser or operating system not supported")

func Profiles(browser string) ([]Profile, error) {
	if browser != "chrome" {
		return nil, ErrUnsupported
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, errors.New("home directory unavailable")
	}
	var root string
	switch runtime.GOOS {
	case "darwin":
		root = filepath.Join(home, "Library/Application Support/Google/Chrome")
	case "linux":
		config := os.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(config) {
			config = filepath.Join(home, ".config")
		}
		root = filepath.Join(config, "google-chrome")
	default:
		return nil, ErrUnsupported
	}
	data, err := os.ReadFile(filepath.Join(root, "Local State"))
	if err != nil {
		return nil, errors.New("cannot read Chrome profile list")
	}
	var state struct {
		Profile struct {
			InfoCache map[string]struct {
				Name     string `json:"name"`
				UserName string `json:"user_name"`
			} `json:"info_cache"`
			LastUsed string `json:"last_used"`
		} `json:"profile"`
	}
	if json.Unmarshal(data, &state) != nil {
		return nil, errors.New("invalid Chrome profile list")
	}
	profiles := make([]Profile, 0, len(state.Profile.InfoCache))
	for dir, info := range state.Profile.InfoCache {
		if dir == "Default" || (strings.HasPrefix(dir, "Profile ") && filepath.Base(dir) == dir) {
			profiles = append(profiles, Profile{Name: info.Name, Directory: filepath.Join(root, dir), ID: dir, Account: info.UserName, LastUsed: dir == state.Profile.LastUsed})
		}
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Directory < profiles[j].Directory })
	return profiles, nil
}
func SiteKey(host string) string {
	host = strings.TrimPrefix(strings.ToLower(host), ".")
	if net.ParseIP(host) != nil {
		return host
	}
	site, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return site
}
func matches(host, site string) bool {
	host = strings.TrimPrefix(strings.ToLower(host), ".")
	return host == site || strings.HasSuffix(host, "."+site)
}
func validSite(s string) bool {
	if net.ParseIP(s) != nil {
		return s == strings.ToLower(s)
	}
	if s == "" || len(s) > 253 || s != strings.ToLower(s) {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}
func category(s string) string {
	groups := []struct {
		category string
		domains  []string
	}{
		{"email", []string{"google.com", "gmail.com", "outlook.com", "microsoft.com", "live.com", "yahoo.com", "icloud.com", "apple.com"}},
		{"sign-in", []string{"okta.com", "auth0.com", "onelogin.com"}},
		{"password manager", []string{"1password.com", "1password.ca", "1password.eu", "1passwordservices.com", "bitwarden.com", "bitwarden.eu", "lastpass.com", "lastpass.eu", "dashlane.com", "keepersecurity.com", "nordpass.com"}},
		{"bank", []string{"paypal.com", "stripe.com", "chase.com", "bankofamerica.com", "wellsfargo.com", "citibank.com", "capitalone.com"}},
		{"government", []string{"irs.gov"}},
	}
	for _, group := range groups {
		for _, d := range group.domains {
			if matches(s, d) {
				return group.category
			}
		}
	}
	if strings.HasSuffix(s, ".gov") || strings.HasSuffix(s, ".gov.uk") {
		return "government"
	}
	if strings.HasSuffix(s, ".bank") {
		return "bank"
	}
	return ""
}
func sensitive(s string) bool { return category(s) != "" }
func copyFile(src, dst string, required bool) error {
	in, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) && !required {
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		return ErrNoAccess
	}
	if err != nil {
		return ErrSnapshot
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create private database copy")
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		return errors.New("cannot copy cookie database")
	}
	return nil
}
func database(profile Profile, fn func(string) error) (result error) {
	src := filepath.Join(profile.Directory, "Network", "Cookies")
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		src = filepath.Join(profile.Directory, "Cookies")
	}
	dir, err := os.MkdirTemp("", "plori-cookieimport-")
	if err != nil {
		return errors.New("cannot create private directory")
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			result = errors.New("cannot remove private cookie database copy")
		}
	}()
	dst := filepath.Join(dir, "Cookies")
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := copyFile(src+suffix, dst+suffix, suffix == ""); err != nil {
			return err
		}
	}
	out, err := query(context.Background(), dst, "PRAGMA quick_check;")
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		return ErrSnapshot
	}
	return fn(dst)
}

// systemTool names a tool that ships with macOS by its fixed path there, so a program earlier
// on PATH cannot stand in for it and read cookie values or the storage key.
func systemTool(name string) string {
	if runtime.GOOS == "darwin" {
		return "/usr/bin/" + name
	}
	return name
}
func query(ctx context.Context, db, sql string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, systemTool("sqlite3"), "-readonly", "-batch", "-noheader", db, sql)
	out, err := cmd.Output()
	if err != nil {
		return nil, ErrSnapshot
	}
	return out, nil
}
func parse(data []byte, n int) ([][]string, error) {
	if len(data) == 0 {
		return nil, nil
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	rows := make([][]string, 0, len(lines))
	for _, line := range lines {
		fields := strings.Split(string(line), "|")
		if len(fields) != n {
			return nil, errors.New("invalid cookie database output")
		}
		rows = append(rows, fields)
	}
	return rows, nil
}
func Sites(profile Profile) ([]Site, error) {
	var sites []Site
	err := database(profile, func(db string) error {
		out, e := query(context.Background(), db, "SELECT hex(host_key),count(*) FROM cookies GROUP BY host_key;")
		if e != nil {
			return e
		}
		rows, e := parse(out, 2)
		if e != nil {
			return e
		}
		counts := map[string]int{}
		for _, r := range rows {
			h, e := hex.DecodeString(r[0])
			if e != nil {
				return errors.New("invalid cookie database output")
			}
			count, e := strconv.Atoi(r[1])
			if e != nil {
				return errors.New("invalid cookie database output")
			}
			counts[SiteKey(string(h))] += count
		}
		for name, count := range counts {
			sites = append(sites, Site{name, count, sensitive(name), category(name)})
		}
		sort.Slice(sites, func(i, j int) bool { return sites[i].Name < sites[j].Name })
		return nil
	})
	return sites, err
}
func derive(password []byte, rounds int) []byte {
	salt := append([]byte("saltysalt"), 0, 0, 0, 1)
	mac := hmac.New(sha1.New, password)
	mac.Write(salt)
	u := mac.Sum(nil)
	result := append([]byte(nil), u...)
	for i := 1; i < rounds; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(nil)
		for j := range result {
			result[j] ^= u[j]
		}
	}
	return result[:16]
}
func decrypt(encrypted, key []byte, host string, version int) ([]byte, error) {
	if len(encrypted) < 3 {
		return nil, errors.New("cannot decrypt cookie")
	}
	if string(encrypted[:3]) == "v11" {
		return nil, ErrLinuxKeyring
	}
	if string(encrypted[:3]) != "v10" || len(encrypted[3:]) == 0 || len(encrypted[3:])%aes.BlockSize != 0 {
		return nil, errors.New("cannot decrypt cookie")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("cannot decrypt cookie")
	}
	plain := make([]byte, len(encrypted)-3)
	cipher.NewCBCDecrypter(block, bytes.Repeat([]byte{' '}, aes.BlockSize)).CryptBlocks(plain, encrypted[3:])
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("cannot decrypt cookie")
	}
	for _, b := range plain[len(plain)-pad:] {
		if int(b) != pad {
			return nil, errors.New("cannot decrypt cookie")
		}
	}
	plain = plain[:len(plain)-pad]
	if version >= 24 {
		sum := sha256.Sum256([]byte(host))
		if len(plain) < len(sum) || subtle.ConstantTimeCompare(sum[:], plain[:len(sum)]) != 1 {
			return nil, errors.New("cannot decrypt cookie")
		}
		plain = plain[len(sum):]
	}
	return plain, nil
}
func key(ctx context.Context) ([]byte, error) {
	switch runtime.GOOS {
	case "linux":
		return derive([]byte("peanuts"), 1), nil
	case "darwin":
		password, err := readKeychain("Chrome Safe Storage")
		if err != nil {
			return nil, err
		}
		return derive(password, 1003), nil
	default:
		return nil, ErrUnsupported
	}
}
func Import(ctx context.Context, profile Profile, sites []string, dest Destination) (Result, error) {
	return importWithKey(ctx, profile, sites, dest, key)
}
func importWithKey(ctx context.Context, profile Profile, sites []string, dest Destination, loadKey func(context.Context) ([]byte, error)) (Result, error) {
	result := Result{}
	if len(sites) == 0 {
		return result, errors.New("select at least one site")
	}
	if dest == nil {
		return result, errors.New("destination is required")
	}
	seen := map[string]bool{}

	for _, s := range sites {
		if !validSite(s) || seen[s] {
			return result, errors.New("invalid or duplicate site")
		}
		seen[s] = true
		result.Sites = append(result.Sites, SiteResult{Site: s, Skipped: map[string]int{}})
	}
	err := database(profile, func(db string) error {
		return importDatabase(ctx, db, sites, dest, loadKey, &result)
	})
	return result, err
}

func importDatabase(ctx context.Context, db string, sites []string, dest Destination, loadKey func(context.Context) ([]byte, error), result *Result) error {
	versionData, e := query(ctx, db, "SELECT value FROM meta WHERE key='version';")
	if e != nil {
		return e
	}
	version, e := strconv.Atoi(strings.TrimSpace(string(versionData)))
	if e != nil {
		return errors.New("invalid cookie database version")
	}
	hosts, e := selectedHosts(ctx, db, sites)
	if e != nil {
		return e
	}
	if len(hosts) == 0 {
		return nil
	}
	q := "SELECT hex(host_key),hex(name),hex(value),hex(encrypted_value),hex(path),expires_utc,is_secure,is_httponly,samesite,has_expires,hex(top_frame_site_key),has_cross_site_ancestor,source_scheme,source_port FROM cookies WHERE host_key IN (" + strings.Join(hosts, ",") + ");"
	out, e := query(ctx, db, q)
	if e != nil {
		return e
	}
	rows, e := parse(out, 14)
	if e != nil {
		return e
	}
	return importRows(ctx, rows, sites, version, dest, loadKey, result)
}

func selectedHosts(ctx context.Context, db string, sites []string) ([]string, error) {
	hostData, e := query(ctx, db, "SELECT DISTINCT hex(host_key) FROM cookies;")
	if e != nil {
		return nil, e
	}
	hostRows, e := parse(hostData, 1)
	if e != nil {
		return nil, e
	}
	var hosts []string
	for _, row := range hostRows {
		h, decodeErr := hex.DecodeString(row[0])
		if decodeErr != nil {
			return nil, errors.New("invalid cookie database output")
		}
		normalized := strings.TrimPrefix(strings.ToLower(string(h)), ".")
		for _, selected := range sites {
			if matches(normalized, selected) && SiteKey(normalized) == selected {
				hosts = append(hosts, "CAST(X'"+hex.EncodeToString(h)+"' AS TEXT)")
				break
			}
		}
	}
	return hosts, nil
}

func importRows(ctx context.Context, rows [][]string, sites []string, version int, dest Destination, loadKey func(context.Context) ([]byte, error), result *Result) error {
	var e error
	var secret []byte
	keyLoaded := false
	var unsupported bool
	for _, row := range rows {
		fields := make([][]byte, 6)
		for i, col := range []int{0, 1, 2, 3, 4, 10} {
			fields[i], e = hex.DecodeString(row[col])
			if e != nil {
				return errors.New("invalid cookie database output")
			}
		}
		host := string(fields[0])
		index := siteIndex(host, sites)
		if index < 0 {
			return errors.New("unexpected cookie host")
		}
		item := &result.Sites[index]
		nums := make([]int64, 8)
		for i, col := range []int{5, 6, 7, 8, 9, 11, 12, 13} {
			nums[i], e = strconv.ParseInt(row[col], 10, 64)
			if e != nil {
				return errors.New("invalid cookie database output")
			}
		}
		expires := float64(nums[0])/1e6 - 11644473600
		if nums[4] != 0 && expires <= float64(time.Now().Unix()) {
			item.Skipped["expired"]++
			continue
		}
		value := fields[2]
		if len(fields[3]) > 0 {
			if !keyLoaded {
				secret, e = loadKey(ctx)
				if e != nil {
					return e
				}
				keyLoaded = true
			}
			value, e = decrypt(fields[3], secret, host, version)
			if errors.Is(e, ErrLinuxKeyring) {
				item.Skipped["Linux keyring unsupported"]++
				unsupported = true
				continue
			}
			if e != nil {
				item.Skipped["could not decrypt"]++
				continue
			}
		}
		c := cookieParam(fields, nums, value, host, expires)
		if e = dest.SetCookies(ctx, []*network.CookieParam{c}); e != nil {
			item.Skipped["destination error"]++
			return errors.New("cannot write cookie to destination")
		}
		item.Imported++
	}
	if unsupported {
		return ErrLinuxKeyring
	}
	return nil
}

func cookieParam(fields [][]byte, nums []int64, value []byte, host string, expires float64) *network.CookieParam {
	c := &network.CookieParam{Name: string(fields[1]), Value: string(value), Domain: host, Path: string(fields[4]), Secure: nums[1] != 0, HTTPOnly: nums[2] != 0, SourcePort: nums[7]}
	if nums[4] != 0 {
		c.Expires = cdp.TimeSinceEpoch(expires)
	}
	switch nums[3] {
	case 0:
		c.SameSite = network.CookieSameSiteNone
	case 1:
		c.SameSite = network.CookieSameSiteLax
	case 2:
		c.SameSite = network.CookieSameSiteStrict
	}
	switch nums[6] {
	case 1:
		c.SourceScheme = network.CookieSourceSchemeNonSecure
	case 2:
		c.SourceScheme = network.CookieSourceSchemeSecure
	default:
		c.SourceScheme = network.CookieSourceSchemeUnset
	}
	if len(fields[5]) > 0 {
		c.PartitionKey = &network.CookiePartitionKey{TopLevelSite: string(fields[5]), HasCrossSiteAncestor: nums[5] != 0}
	}
	return c
}

func siteIndex(host string, sites []string) int {
	index := -1
	for i, s := range sites {
		if matches(host, s) && (index < 0 || len(s) > len(sites[index])) {
			index = i
		}
	}
	return index
}

func UserError(err error) error {
	switch {
	case errors.Is(err, ErrKeyNotFound):
		return errors.New("no Chrome cookie key found on this Mac; open Chrome once and try again")
	case errors.Is(err, ErrKeyDenied):
		return errors.New("access denied in the Keychain prompt")
	case errors.Is(err, ErrNoAccess):
		return errors.New("the system denied access to Chrome's files; allow this terminal under System Settings > Privacy & Security > Files and Folders (or Full Disk Access) and try again")
	case errors.Is(err, ErrSnapshot):
		return errors.New("chrome's cookie file could not be read; close Chrome and try again")
	case errors.Is(err, ErrUnsupported), errors.Is(err, ErrLinuxKeyring):
		return errors.New("cookie import is not supported on this system")
	default:
		return err
	}
}
