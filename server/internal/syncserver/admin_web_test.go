package syncserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdminWebBrowserFlow(t *testing.T) {
	f := setup(t)
	const adminPassword = "dedicated browser admin password"
	hashFile := filepath.Join(t.TempDir(), "admin.phc")
	if err := WriteAdminPassword(hashFile, adminPassword); err != nil {
		t.Fatal(err)
	}
	hash, err := readAdminHash(hashFile)
	if err != nil {
		t.Fatal(err)
	}
	web := &adminWeb{server: f.server, host: "127.0.0.1:8081", hash: hash, sessions: make(map[string]adminBrowserSession)}
	origin := "http://" + web.host
	var cookie *http.Cookie
	request := func(method, path, source string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.RemoteAddr = "127.0.0.1:12345"
		if method == "POST" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", source)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		return w
	}

	loginPage := request("GET", "/", "", nil, 200)
	if !strings.Contains(loginPage.Body.String(), "Administrator sign-in") {
		t.Fatal("login screen missing")
	}
	if got := loginPage.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q, want same-origin so browser form submissions retain their Origin", got)
	}
	request("POST", "/action", origin, url.Values{"action": {"users.disable"}, "user": {"1"}}, 403)
	request("GET", "/vault-setup.js", "", nil, 404)
	request("POST", "/login", origin, url.Values{"password": {f.token}}, 401)
	request("POST", "/login", "https://other.invalid", url.Values{"password": {adminPassword}}, 403)
	request("POST", "/login", "null", url.Values{"password": {adminPassword}}, 403)
	w := request("POST", "/login", origin, url.Values{"password": {adminPassword}}, 303)
	cookie = w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != 1800 {
		t.Fatal("invalid browser session cookie")
	}
	page := request("GET", "/", "", nil, 200).Body.String()
	script := request("GET", "/vault-setup.js", "", nil, 200)
	if !strings.HasPrefix(script.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(script.Body.String(), "ObsidianKeyHash") {
		t.Fatal("vault setup script missing")
	}
	account := `<span class="account"><strong>Owner</strong><span class="secondary">owner@local.invalid</span></span>`
	if strings.Count(page, account) != 2 || strings.Contains(page, `class="grant"`) || strings.Contains(page, "Revoke access") {
		t.Fatal("single co-owner and their session should show the account email and omit unavailable actions")
	}
	csrf := regexp.MustCompile(`name="csrf" value="([a-f0-9]{64})"`).FindStringSubmatch(page)
	if len(csrf) != 2 || !strings.Contains(page, f.vault.ID) {
		t.Fatal("dashboard did not render")
	}
	action := func(name string, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		form.Set("action", name)
		form.Set("csrf", csrf[1])
		return request("POST", "/action", origin, form, status)
	}
	request("POST", "/action", origin, url.Values{"action": {"users.disable"}, "user": {"1"}, "csrf": {"forged"}}, 403)
	const email = "browser-user@local.invalid"
	const password = "disposable test password"
	action("users.add", url.Values{"email": {email}, "name": {"<script>unsafe</script>"}, "password": {password}}, 303)
	user, err := f.s.UserByEmail(email)
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.Itoa(user.ID)
	if page = request("GET", "/", "", nil, 200).Body.String(); strings.Contains(page, "<script>unsafe") || !strings.Contains(page, "&lt;script&gt;") {
		t.Fatal("user name was not safely escaped")
	}
	vaultForm := url.Values{
		"name": {"Browser vault"}, "user": {id},
		"salt":    {"0102030405060708090a0b0c0d0e0f10"},
		"keyhash": {"invalid"},
	}
	if page := action("vaults.create", vaultForm, 200).Body.String(); !strings.Contains(page, "Could not prepare vault encryption") {
		t.Fatal("invalid vault metadata should be rejected")
	}
	vaultForm.Set("keyhash", "ba4e4bd2ff43fb9e6b17436fb41ce0ecb6dfd84ec429ce7682fb97804eed0806")
	action("vaults.create", vaultForm, 303)
	vaults, err := f.s.VaultsFor(user.ID)
	if err != nil || len(vaults) != 1 || vaults[0].Name != "Browser vault" || vaults[0].Encryption != 3 || vaults[0].KeyHash != vaultForm.Get("keyhash") || vaults[0].Salt != vaultForm.Get("salt") {
		t.Fatalf("created vault metadata or ownership did not match: %v", err)
	}
	if f.s.Access(1, vaults[0].ID) == nil {
		t.Fatal("vault was incorrectly assigned to the default owner")
	}
	action("users.quota", url.Values{"user": {id}, "storage": {"10000"}, "vaults": {"4"}, "file": {"4096"}}, 303)
	user, err = f.s.User(user.ID)
	if err != nil || user.MaxStorage != 10000 || user.MaxVaults != 4 || user.MaxFile != 4096 {
		t.Fatal("quota update failed", err)
	}
	membership := url.Values{"user": {id}, "vault": {f.vault.ID}}
	if review := action("vaults.grant", membership, 200).Body.String(); !strings.Contains(review, "delete the remote vault for everyone") || !strings.Contains(review, "("+email+") access to <strong>Test vault</strong>") || f.s.Access(user.ID, f.vault.ID) == nil {
		t.Fatal("grant review missing or applied early")
	}
	action("vaults.grant-confirm", membership, 303)
	token, err := f.s.SignIn(email, password)
	if err != nil {
		t.Fatal(err)
	}
	coowner := *f
	coowner.token = token
	conn := dial(t, &coowner, 0, true)
	defer conn.CloseNow()
	ready(t, conn)
	action("sessions.revoke", url.Values{"user": {id}, "session": {tokenHash(token)}}, 303)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err = conn.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("revocation did not close the Sync socket: %v", err)
	}
	action("vaults.revoke", membership, 303)
	if f.s.Access(user.ID, f.vault.ID) == nil {
		t.Fatal("membership not revoked")
	}
	token, err = f.s.SignIn(email, password)
	if err != nil {
		t.Fatal(err)
	}
	action("users.password-reset", url.Values{"user": {id}, "password": {"replacement user password"}}, 303)
	if f.s.Authorize(token) == nil {
		t.Fatal("password reset did not revoke previous sessions")
	}
	action("users.disable", url.Values{"user": {id}}, 303)
	if _, err = f.s.SignIn(email, "replacement user password"); err == nil {
		t.Fatal("disabled user could sign in")
	}
	action("users.enable", url.Values{"user": {id}}, 303)
	if _, err = f.s.SignIn(email, "replacement user password"); err != nil {
		t.Fatal(err)
	}
	request("POST", "/logout", origin, url.Values{"csrf": {csrf[1]}}, 303)
	request("POST", "/action", origin, url.Values{"action": {"users.disable"}, "user": {"1"}, "csrf": {csrf[1]}}, 403)
}

func TestAdminWebListenerIsolation(t *testing.T) {
	f := setup(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	f.s.Config.AdminListen = listener.Addr().String()
	stop, err := f.server.StartAdminWeb()
	if err != nil {
		t.Fatal("disabled dashboard tried to bind port", err)
	}
	stop()
	file := filepath.Join(t.TempDir(), "admin.phc")
	if err = WriteAdminPassword(file, "dedicated admin test password"); err != nil {
		t.Fatal(err)
	}
	f.s.Config.AdminPasswordHashFile = file
	if _, err = f.server.StartAdminWeb(); err == nil {
		t.Fatal("enabled dashboard ignored bind failure")
	}
	listener.Close()
	if err = os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = f.server.StartAdminWeb(); err == nil {
		t.Fatal("enabled dashboard accepted a non-private credential file")
	}
	if err = os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	stop, err = f.server.StartAdminWeb()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for address, expected := range map[string]bool{"http://" + f.s.Config.AdminListen: true, f.http.URL: false} {
		response, err := http.Get(address + "/")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || strings.Contains(string(body), "Administrator sign-in") != expected {
			t.Fatal("dashboard listener is not isolated", err)
		}
	}
	bad, _ := http.NewRequest("GET", "http://"+f.s.Config.AdminListen+"/", nil)
	bad.Host = "public.example"
	response, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatal("unexpected host accepted")
	}
}
