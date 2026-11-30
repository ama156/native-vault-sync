package syncserver

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed admin_web.html
var adminHTML string

//go:embed admin_scrypt.js
var adminScryptJS string

//go:embed admin_vaults.js
var adminVaultsJS string

var adminTemplate = template.Must(template.New("admin").Parse(adminHTML))

const adminCookie = "vault_sync_admin"
const adminLifetime = 30 * time.Minute

func WriteAdminPassword(path, password string) error {
	hash, err := PasswordHash(password)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".admin-password-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = io.WriteString(file, hash+"\n")
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func readAdminHash(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("admin_password_hash_file must be an absolute path")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 512 {
		return "", errors.New("admin password hash must be a private regular file (0600 or 0400)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	hash := strings.TrimSpace(string(data))
	p := strings.Split(hash, "$")
	if len(p) == 6 && p[0] == "" && p[1] == "argon2id" && p[2] == "v=19" && p[3] == "m=65536,t=3,p=2" {
		salt, a := base64.RawStdEncoding.DecodeString(p[4])
		key, b := base64.RawStdEncoding.DecodeString(p[5])
		if a == nil && b == nil && len(salt) == 16 && len(key) == 32 {
			return hash, nil
		}
	}
	return "", errors.New("invalid admin password hash; regenerate it with admin-password")
}

type adminWeb struct {
	server     *Server
	hash, host string
	limiter    rateLimiter
	mu         sync.Mutex
	sessions   map[string]adminBrowserSession
}

type adminBrowserSession struct {
	csrf    string
	expires time.Time
}

func (s *Server) StartAdminWeb() (func(), error) {
	c := s.Store.Config
	if c.AdminPasswordHashFile == "" {
		return func() {}, nil
	}
	host, port, err := net.SplitHostPort(c.AdminListen)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port || (host != "127.0.0.1" && host != "0.0.0.0") {
		return nil, errors.New("admin_listen requires 127.0.0.1:PORT or 0.0.0.0:PORT for a private Docker network")
	}
	_, syncPort, _ := net.SplitHostPort(c.Listen)
	if port == syncPort {
		return nil, errors.New("admin_listen must use a different port from Sync")
	}
	hash, err := readAdminHash(c.AdminPasswordHashFile)
	if err != nil {
		return nil, fmt.Errorf("load admin dashboard credentials: %w", err)
	}
	listener, err := net.Listen("tcp4", c.AdminListen)
	if err != nil {
		return nil, fmt.Errorf("listen for admin dashboard: %w", err)
	}
	web := &adminWeb{server: s, hash: hash, host: net.JoinHostPort("127.0.0.1", port), sessions: make(map[string]adminBrowserSession)}
	srv := &http.Server{Handler: web, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.Log.Error("admin dashboard listener failed", "error", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			srv.Close()
		}
	}, nil
}

func (a *adminWeb) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; style-src 'unsafe-inline'; script-src 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// A no-referrer policy makes browser form POSTs send Origin: null.
	w.Header().Set("Referrer-Policy", "same-origin")
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(peer)
	if !(ip.IsLoopback() || ip.IsPrivate()) || r.Host != a.host ||
		r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" {
		http.Error(w, "Use the admin page through its SSH tunnel.", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		if r.Header.Get("Origin") != "http://"+a.host {
			http.Error(w, "Invalid origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
	}
	var token string
	if cookie, err := r.Cookie(adminCookie); err == nil {
		token = cookie.Value
	}
	key := tokenHash(token)
	a.mu.Lock()
	session, exists := a.sessions[key]
	valid := exists && time.Now().Before(session.expires)
	a.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/":
		if !valid {
			a.render(w, adminPage{})
			return
		}
		a.dashboard(w, session, adminPage{Done: r.URL.Query().Get("notice") == "done"})
	case r.Method == http.MethodPost && r.URL.Path == "/login":
		a.login(w, r, key)
	case r.Method == http.MethodGet && r.URL.Path == "/vault-setup.js" && valid:
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, adminScryptJS)
		io.WriteString(w, adminVaultsJS)
	case r.Method == http.MethodPost && (r.URL.Path == "/action" || r.URL.Path == "/logout"):
		if !valid || r.PostForm.Get("csrf") != session.csrf {
			http.Error(w, "Invalid or expired session", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/logout" {
			a.mu.Lock()
			delete(a.sessions, key)
			a.mu.Unlock()
			a.cookie(w, "", -1)
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		a.action(w, r, session)
	default:
		http.NotFound(w, r)
	}
}

func (a *adminWeb) cookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge})
}

func (a *adminWeb) login(w http.ResponseWriter, r *http.Request, previous string) {
	if !a.limiter.allow("admin-login", 5) {
		http.Error(w, "Too many login attempts. Try again in a minute.", http.StatusTooManyRequests)
		return
	}
	select {
	case a.server.loginSlots <- struct{}{}:
		defer func() { <-a.server.loginSlots }()
	default:
		http.Error(w, "Authentication busy", http.StatusTooManyRequests)
		return
	}
	if !verifyPassword(a.hash, r.PostForm.Get("password")) {
		w.WriteHeader(http.StatusUnauthorized)
		a.render(w, adminPage{Error: "Invalid administrator password."})
		return
	}
	token := RandomHex(32)
	now := time.Now()
	a.mu.Lock()
	delete(a.sessions, previous)
	for key, session := range a.sessions {
		if !now.Before(session.expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= 32 {
		a.mu.Unlock()
		http.Error(w, "Too many admin sessions", http.StatusTooManyRequests)
		return
	}
	a.sessions[tokenHash(token)] = adminBrowserSession{RandomHex(32), now.Add(adminLifetime)}
	a.mu.Unlock()
	a.cookie(w, token, int(adminLifetime.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type adminVault struct {
	ID, Name          string
	Members, Eligible []User
}
type adminSessionRow struct {
	ID, Created, Expires string
	User                 User
}
type adminGrant struct {
	Vault Vault
	User  User
}
type adminPage struct {
	CSRF, Error         string
	Done                bool
	Grant               *adminGrant
	Users, EnabledUsers []User
	Vaults              []adminVault
	Sessions            []adminSessionRow
}

func (a *adminWeb) render(w http.ResponseWriter, p adminPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := adminTemplate.Execute(w, p); err != nil {
		a.server.Log.Error("admin dashboard template failed")
	}
}
func (a *adminWeb) dashboard(w http.ResponseWriter, session adminBrowserSession, p adminPage) {
	p.CSRF = session.csrf
	s := a.server.Store
	users, err := s.Users()
	usersByID := make(map[int]User, len(users))
	if err == nil {
		p.Users = users
		for _, user := range users {
			usersByID[user.ID] = user
			if !user.Disabled {
				p.EnabledUsers = append(p.EnabledUsers, user)
			}
		}
		var vaults []Vault
		vaults, err = s.Vaults()
		for _, v := range vaults {
			var members []int
			members, err = s.Members(v.ID)
			if err != nil {
				break
			}
			row := adminVault{ID: v.ID, Name: v.Name}
			for _, id := range members {
				row.Members = append(row.Members, adminAccount(usersByID, id))
			}
			for _, user := range p.EnabledUsers {
				if !slices.Contains(members, user.ID) {
					row.Eligible = append(row.Eligible, user)
				}
			}
			p.Vaults = append(p.Vaults, row)
		}
	}
	if err == nil {
		var data any
		data, err = s.admin(AdminRequest{Action: "sessions.list"})
		if err == nil {
			for _, row := range data.([]map[string]any) {
				p.Sessions = append(p.Sessions, adminSessionRow{
					ID: row["id"].(string), User: adminAccount(usersByID, row["user"].(int)),
					Created: time.UnixMilli(row["created"].(int64)).UTC().Format(time.RFC3339),
					Expires: time.UnixMilli(row["expires"].(int64)).UTC().Format(time.RFC3339),
				})
			}
		}
	}
	sort.SliceStable(p.Sessions, func(i, j int) bool { return p.Sessions[i].User.ID < p.Sessions[j].User.ID })
	if err != nil {
		p.Error = "Some dashboard data could not be loaded."
	}
	a.render(w, p)
}

func adminAccount(users map[int]User, id int) User {
	if user, ok := users[id]; ok {
		return user
	}
	return User{ID: id, Name: fmt.Sprintf("User #%d", id)}
}

func (a *adminWeb) action(w http.ResponseWriter, r *http.Request, session adminBrowserSession) {
	form := r.PostForm
	req := AdminRequest{Action: form.Get("action"), Vault: form.Get("vault"), Session: form.Get("session")}
	if req.Action != "users.add" {
		id, err := strconv.Atoi(form.Get("user"))
		if err != nil || id < 1 {
			http.Error(w, "Invalid user", 400)
			return
		}
		req.User = id
	}
	if len(req.Vault) > 64 || len(req.Session) > 64 {
		http.Error(w, "Invalid identifier", 400)
		return
	}
	switch req.Action {
	case "users.add":
		req.Email, req.Name, req.Password = form.Get("email"), form.Get("name"), form.Get("password")
	case "users.password-reset":
		req.Password = form.Get("password")
	case "users.quota":
		var err1, err2, err3 error
		req.Storage, err1 = strconv.ParseInt(form.Get("storage"), 10, 64)
		req.Vaults, err2 = strconv.Atoi(form.Get("vaults"))
		req.File, err3 = strconv.ParseInt(form.Get("file"), 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || req.Storage < 1 || req.Vaults < 1 || req.File < 1 {
			http.Error(w, "Invalid quota", 400)
			return
		}
	case "vaults.create":
		req.Name, req.Salt, req.KeyHash = strings.TrimSpace(form.Get("name")), form.Get("salt"), form.Get("keyhash")
		_, saltErr := hex.DecodeString(req.Salt)
		_, hashErr := hex.DecodeString(req.KeyHash)
		if saltErr != nil || hashErr != nil || len(req.Salt) != 32 || len(req.KeyHash) != 64 || req.KeyHash != strings.ToLower(req.KeyHash) {
			a.dashboard(w, session, adminPage{Error: "Could not prepare vault encryption. Open Create vault and try again."})
			return
		}
	case "vaults.grant":
		store := a.server.Store
		vault, vaultErr := store.Vault(req.Vault)
		user, userErr := store.User(req.User)
		if vaultErr != nil || userErr != nil || user.Disabled || store.Access(user.ID, vault.ID) == nil {
			a.dashboard(w, session, adminPage{Error: "Choose an enabled user who does not already have access to this vault."})
			return
		}
		a.dashboard(w, session, adminPage{Grant: &adminGrant{Vault: vault, User: user}})
		return
	case "vaults.grant-confirm":
		req.Action = "vaults.grant"
	case "users.enable", "users.disable", "vaults.revoke", "sessions.revoke":
	default:
		http.Error(w, "Unknown action", 400)
		return
	}
	select {
	case a.server.loginSlots <- struct{}{}:
		defer func() { <-a.server.loginSlots }()
	default:
		http.Error(w, "Administration busy", 429)
		return
	}
	if _, err := a.server.runAdmin(req); err != nil {
		a.dashboard(w, session, adminPage{Error: err.Error()})
		return
	}
	http.Redirect(w, r, "/?notice=done", http.StatusSeeOther)
}
