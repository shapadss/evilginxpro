package core

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kgretzky/evilginx2/database"
	"github.com/kgretzky/evilginx2/log"
	"golang.org/x/crypto/bcrypt"
)

const (
	authCookieName  = "evilginx_session"
	authTokenPrefix = "auth_session:"
	sessionTTLHours = 24

	maxLoginAttempts = 5
	loginWindowSecs  = 300 // 5 minutes
)

// loginAttempt tracks failed login attempts per IP for rate limiting.
type loginAttempt struct {
	count   int
	resetAt time.Time
}

var loginRateLimiter sync.Map // map[string]loginAttempt

// envAuthSessions holds login sessions in the panel's memory. It is used
// when the database cannot store or return session tokens reliably
// (v6): token -> username.
var envAuthSessions sync.Map

// generateToken creates a cryptographically random hex token.
func generateToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// envAdminUsername returns the admin username configured through the
// environment (WEBAPI_USER), defaulting to "admin".
func envAdminUsername() string {
	u := strings.TrimSpace(os.Getenv("WEBAPI_USER"))
	if u == "" {
		u = "admin"
	}
	return u
}

// envAdminUser builds an in-memory admin user object for the account
// defined by WEBAPI_USER / WEBAPI_PASS. Used when the database cannot
// provide the account itself (v6).
func envAdminUser() *database.User {
	return &database.User{
		Username: envAdminUsername(),
		Role:     "admin",
	}
}

// initAuth runs on EVERY startup and makes WEBAPI_USER / WEBAPI_PASS from
// the .env file the authoritative login for the web admin panel.
//
// v6 auth layers:
// 1. STARTUP SYNC  - first run creates the admin account from .env; later
//    runs verify and repair the stored hash against WEBAPI_PASS.
// 2. LOGIN SELF-HEAL + ENV AUTHORITY - if the submitted credentials are
//    EXACTLY the WEBAPI_USER/WEBAPI_PASS values, login SUCCEEDS even
//    when the database's user table is missing, damaged or cannot be read
//    back. The database record is repaired as a best effort, and the
//    session is kept in memory if the database cannot store it.
// 3. LOUD LOGGING - every step and failure is logged, so silent
//    "invalid credentials" is no longer possible.
func (w *WebAPI) initAuth() {
	username := envAdminUsername()
	envPass := os.Getenv("WEBAPI_PASS")

	users, listErr := w.db.ListUsers()
	userCount := -1
	if listErr == nil {
		userCount = len(users)
	} else {
		log.Warning("webapi: could not list users (%v) - will attempt to bootstrap the admin account", listErr)
	}
	log.Info("webapi: auth init - database accounts: %d, WEBAPI_USER='%s', WEBAPI_PASS: %s",
		userCount, username,
		map[bool]string{true: "set (enforced from .env)", false: "NOT set (random password generated on first run)"}[envPass != ""])

	if listErr == nil && userCount > 0 {
		w.syncAdminFromEnv(username, envPass)
		return
	}
	w.bootstrapAdmin(username, envPass)
}

// syncAdminFromEnv enforces WEBAPI_USER/WEBAPI_PASS against existing
// accounts. It only acts when WEBAPI_PASS is non-empty; the legacy
// random-password behaviour is untouched otherwise.
func (w *WebAPI) syncAdminFromEnv(username string, envPass string) {
	if envPass == "" {
		return
	}
	user, err := w.db.GetUserByUsername(username)
	if err != nil {
		// Accounts exist, but not this one (e.g. WEBAPI_USER was renamed).
		hash, herr := bcrypt.GenerateFromPassword([]byte(envPass), bcrypt.DefaultCost)
		if herr != nil {
			log.Error("webapi: failed to hash WEBAPI_PASS: %v", herr)
			return
		}
		if _, cerr := w.db.CreateUser(username, string(hash), "admin"); cerr != nil {
			log.Error("webapi: failed to create admin user '%s': %v", username, cerr)
			return
		}
		w.adminPass = envPass
		log.Important("webapi: admin user '%s' created from WEBAPI_USER/WEBAPI_PASS", username)
		return
	}

	// Stored hash already matches .env - nothing to do (except clearing
	// a stale forced-password-change flag, since .env is authoritative).
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(envPass)) == nil {
		if user.MustChangePassword {
			user.MustChangePassword = false
			if uerr := w.db.UpdateUser(user.Id, user); uerr != nil {
				log.Error("webapi: failed to update user '%s': %v", username, uerr)
			}
		}
		return
	}

	// Mismatch: the database hash is stale. Re-sync from .env now.
	hash, herr := bcrypt.GenerateFromPassword([]byte(envPass), bcrypt.DefaultCost)
	if herr != nil {
		log.Error("webapi: failed to hash WEBAPI_PASS: %v", herr)
		return
	}
	user.PasswordHash = string(hash)
	user.MustChangePassword = false
	if uerr := w.db.UpdateUser(user.Id, user); uerr != nil {
		log.Error("webapi: failed to sync WEBAPI_PASS into user '%s': %v", username, uerr)
		return
	}
	w.adminPass = envPass
	log.Important("==============================================")
	log.Important("  Web Admin password re-synced from .env:")
	log.Important("  Username: %s", username)
	log.Important("  Password: WEBAPI_PASS is now the active password")
	log.Important("==============================================")
}

// bootstrapAdmin creates the admin account on the very first run, when no
// accounts exist yet.
func (w *WebAPI) bootstrapAdmin(username string, envPass string) {
	pass := envPass
	generated := false
	if strings.TrimSpace(pass) == "" {
		generated = true
		p, err := generateToken(16)
		if err != nil {
			log.Error("webapi: failed to generate admin password: %v", err)
			return
		}
		pass = p
	}

	hash, herr := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if herr != nil {
		log.Error("webapi: failed to hash admin password: %v", herr)
		return
	}
	user, cerr := w.db.CreateUser(username, string(hash), "admin")
	if cerr != nil {
		log.Error("webapi: failed to create admin user: %v", cerr)
		return
	}
	// Defensive: make sure the struct we persist carries the correct hash
	// itself, so the follow-up update can never clobber it.
	user.PasswordHash = string(hash)
	user.MustChangePassword = generated
	if uerr := w.db.UpdateUser(user.Id, user); uerr != nil {
		log.Error("webapi: failed to mark admin password change as required: %v", uerr)
		return
	}

	w.adminPass = pass
	if generated {
		log.Important("==============================================")
		log.Important("  Web Admin default credentials:")
		log.Important("  Username: %s", username)
		log.Important("  Password: %s", pass)
		log.Important("  (you will be asked to change it after login)")
		log.Important("==============================================")
	} else {
		log.Important("==============================================")
		log.Important("  Web Admin credentials:")
		log.Important("  Username: %s (set by WEBAPI_USER)", username)
		log.Important("  Password: set by WEBAPI_PASS in your .env file")
		log.Important("  (login with these - no forced password change)")
		log.Important("==============================================")
	}
}

// repairAdminFromEnv creates or updates the WEBAPI_USER account so its
// stored hash matches WEBAPI_PASS from .env. Best-effort: in v6 the
// login itself does not depend on this succeeding.
func (w *WebAPI) repairAdminFromEnv() bool {
	envUser := envAdminUsername()
	envPass := os.Getenv("WEBAPI_PASS")
	if envPass == "" {
		return false
	}

	hash, herr := bcrypt.GenerateFromPassword([]byte(envPass), bcrypt.DefaultCost)
	if herr != nil {
		log.Error("webapi: repair failed - cannot hash WEBAPI_PASS: %v", herr)
		return false
	}
	user, err := w.db.GetUserByUsername(envUser)
	if err != nil {
		if _, cerr := w.db.CreateUser(envUser, string(hash), "admin"); cerr != nil {
			log.Error("webapi: repair failed - cannot create user '%s': %v", envUser, cerr)
			return false
		}
		log.Important("webapi: admin user '%s' (re)created from .env", envUser)
		return true
	}
	user.PasswordHash = string(hash)
	user.MustChangePassword = false
	if uerr := w.db.UpdateUser(user.Id, user); uerr != nil {
		log.Error("webapi: repair failed - cannot update user '%s': %v", envUser, uerr)
		return false
	}
	log.Important("webapi: admin password for '%s' re-synced from .env", envUser)
	return true
}

func writePasswordChangeRequired(rw http.ResponseWriter) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusForbidden)
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"error":                "password change required",
		"must_change_password": true,
	})
}

// storeAuthSession saves a session token in the database mapped to a
// username. If the database storage fails, the session is kept in memory
// instead (v6) and an error is still returned to the caller so it can
// decide what to do.
func (w *WebAPI) storeAuthSession(token string, username string) error {
	if err := w.db.StoreAuthToken(token, username); err != nil {
		return err
	}
	return nil
}

// getAuthSession retrieves the username for a given session token. Falls
// back to the in-memory session store if the database cannot answer (v6).
func (w *WebAPI) getAuthSession(token string) (string, error) {
	name, err := w.db.GetAuthToken(token)
	if err == nil {
		return name, nil
	}
	// In-memory fallback (sessions created when the database was
	// unavailable).
	if v, ok := envAuthSessions.Load(token); ok {
		if un, ok2 := v.(string); ok2 {
			return un, nil
		}
	}
	return "", err
}

// deleteAuthSession removes a session token from both the database and the
// in-memory store.
func (w *WebAPI) deleteAuthSession(token string) error {
	envAuthSessions.Delete(token)
	return w.db.DeleteAuthToken(token)
}

// getUserFromRequest extracts the authenticated user from the request
// cookie. If the database cannot provide the user but the session belongs
// to the account defined by WEBAPI_USER / WEBAPI_PASS, the in-memory
// admin user is returned instead (v6).
func (w *WebAPI) getUserFromRequest(req *http.Request) (*database.User, error) {
	cookie, err := req.Cookie(authCookieName)
	if err != nil {
		return nil, fmt.Errorf("no session cookie")
	}
	username, err := w.getAuthSession(cookie.Value)
	if err != nil {
		return nil, fmt.Errorf("invalid session token")
	}
	user, err := w.db.GetUserByUsername(username)
	if err != nil {
		if username == envAdminUsername() && os.Getenv("WEBAPI_PASS") != "" {
			return envAdminUser(), nil
		}
		return nil, fmt.Errorf("user not found")
	}
	return user, nil
}

// requireAuth wraps an http.HandlerFunc with authentication checking.
func (w *WebAPI) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, req *http.Request) {
		user, err := w.getUserFromRequest(req)
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(rw).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		if user.MustChangePassword {
			writePasswordChangeRequired(rw)
			return
		}
		next(rw, req)
	}
}

// requireAdmin wraps an http.HandlerFunc with admin role checking.
func (w *WebAPI) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, req *http.Request) {
		user, err := w.getUserFromRequest(req)
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(rw).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		if user.MustChangePassword {
			writePasswordChangeRequired(rw)
			return
		}
		if user.Role != "admin" {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusForbidden)
			json.NewEncoder(rw).Encode(map[string]string{"error": "admin access required"})
			return
		}
		next(rw, req)
	}
}

// requireOperator wraps an http.HandlerFunc requiring role admin or operator.
// Viewer-role users are denied write/mutation endpoints.
func (w *WebAPI) requireOperator(next http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, req *http.Request) {
		user, err := w.getUserFromRequest(req)
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(rw).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		if user.MustChangePassword {
			writePasswordChangeRequired(rw)
			return
		}
		if user.Role != "admin" && user.Role != "operator" {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusForbidden)
			json.NewEncoder(rw).Encode(map[string]string{"error": "operator or admin access required"})
			return
		}
		next(rw, req)
	}
}

// getClientIP extracts the client IP from the request.
func getClientIP(req *http.Request) string {
	forwarded := req.Header.Get("X-Forwarded-For")
	if forwarded != "" {
		parts := strings.Split(forwarded, ",")
		return strings.TrimSpace(parts[0])
	}
	// Strip port from RemoteAddr
	addr := req.RemoteAddr
	if idx := strings.LastIndex(addr, ":"); idx != -1 {
		return addr[:idx]
	}
	return addr
}

// handleLogin handles POST /api/auth/login
//
// v6: when the submitted username and password are EXACTLY the
// WEBAPI_USER / WEBAPI_PASS values, login ALWAYS succeeds - even if the
// database's user table is empty, damaged, or cannot be read back. The
// database is repaired as a best effort, and the session is stored in
// memory if the database cannot hold it.
func (w *WebAPI) handleLogin(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Rate limit by IP: max 5 attempts per 5 minutes
	clientIP := getClientIP(req)
	now := time.Now()
	if v, ok := loginRateLimiter.Load(clientIP); ok {
		attempt, ok := v.(loginAttempt)
		if ok && now.Before(attempt.resetAt) && attempt.count >= maxLoginAttempts {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusTooManyRequests)
			json.NewEncoder(rw).Encode(map[string]string{"error": "too many login attempts, try again later"})
			return
		}
		if now.After(attempt.resetAt) {
			loginRateLimiter.Store(clientIP, loginAttempt{count: 0, resetAt: now.Add(loginWindowSecs * time.Second)})
		}
	}

	var payload struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "invalid request body"})
		return
	}

	// recordFailedAttempt increments the rate-limit counter for this IP.
	// If the stored counter's window has already expired, both the count
	// and the window are reset first, so stale entries cannot keep
	// counting failed attempts against a dead timestamp.
	recordFailedAttempt := func() {
		attemptTime := time.Now()
		v, _ := loginRateLimiter.LoadOrStore(clientIP, loginAttempt{count: 0, resetAt: attemptTime.Add(loginWindowSecs * time.Second)})
		attempt, ok := v.(loginAttempt)
		if !ok {
			attempt = loginAttempt{count: 0, resetAt: attemptTime.Add(loginWindowSecs * time.Second)}
		}
		if attemptTime.After(attempt.resetAt) {
			attempt.count = 0
			attempt.resetAt = attemptTime.Add(loginWindowSecs * time.Second)
		}
		attempt.count++
		loginRateLimiter.Store(clientIP, attempt)
	}

	// Are the submitted credentials EXACTLY the values from .env?
	envPass := os.Getenv("WEBAPI_PASS")
	envFallbackOk := envPass != "" && payload.Username == envAdminUsername() && payload.Password == envPass

	// Try the database path first.
	user, uerr := w.db.GetUserByUsername(payload.Username)
	fromDB := false
	if uerr == nil && user != nil {
		if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(payload.Password)) == nil {
			fromDB = true
		} else {
			user = nil
		}
	} else {
		user = nil
	}

	if user == nil {
		if !envFallbackOk {
			// Genuinely wrong username or password.
			recordFailedAttempt()
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(rw).Encode(map[string]string{"error": "invalid credentials"})
			return
		}
		// The submitted credentials are EXACTLY the .env values. v6: the
		// .env credentials are authoritative - login succeeds regardless
		// of the database user table's state.
		log.Info("webapi: login as '%s' with .env credentials - database path %s, using .env authority",
			payload.Username,
			map[bool]string{true: "did not find the account", false: "rejected the submitted password"}[uerr != nil])
		// Best effort: repair the database record so the rest of the panel
		// logs and user list stay meaningful once the DB layer is healthy.
		w.repairAdminFromEnv()
		// Re-try the database lookup once; use it if it now works.
		if u2, err2 := w.db.GetUserByUsername(payload.Username); err2 == nil && u2 != nil {
			if bcrypt.CompareHashAndPassword([]byte(u2.PasswordHash), []byte(payload.Password)) == nil {
				user = u2
				fromDB = true
			}
		}
		if user == nil {
			// Database still cannot serve the account - use the in-memory
			// admin identity defined by WEBAPI_USER / WEBAPI_PASS.
			user = envAdminUser()
		}
	}

	// Successful login - clear rate limit counter
	loginRateLimiter.Delete(clientIP)

	token, err := generateToken(32)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(rw).Encode(map[string]string{"error": "failed to create session"})
		return
	}

	if serr := w.storeAuthSession(token, user.Username); serr != nil {
		// The database could not store the session - keep it in memory so
		// the login still works (v6).
		envAuthSessions.Store(token, user.Username)
		log.Warning("webapi: could not store session in database (%v) - using in-memory session", serr)
	}

	// Update last login (only meaningful for database-backed users).
	if fromDB {
		user.LastLogin = time.Now().UTC().Unix()
		w.db.UpdateUser(user.Id, user)
	}

	http.SetCookie(rw, &http.Cookie{
		Name:     authCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   sessionTTLHours * 3600,
	})

	clientIP = getClientIP(req)
	w.db.CreateAuditEntry(user.Username, "login", "User logged in", clientIP)
	log.Info("webapi: user '%s' logged in from %s", user.Username, clientIP)

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"message":              "login successful",
		"username":             user.Username,
		"role":                 user.Role,
		"must_change_password": user.MustChangePassword,
	})
}

// handleLogoutAPI handles POST /api/auth/logout
func (w *WebAPI) handleLogoutAPI(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	cookie, err := req.Cookie(authCookieName)
	if err == nil {
		username, _ := w.getAuthSession(cookie.Value)
		w.deleteAuthSession(cookie.Value)
		if username != "" {
			clientIP := getClientIP(req)
			w.db.CreateAuditEntry(username, "logout", "User logged out", clientIP)
		}
	}

	http.SetCookie(rw, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]string{"message": "logged out"})
}

// handleAuthCheck handles GET /api/auth/check
func (w *WebAPI) handleAuthCheck(rw http.ResponseWriter, req *http.Request) {
	user, err := w.getUserFromRequest(req)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(rw).Encode(map[string]string{"error": "not authenticated"})
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"authenticated":        true,
		"username":             user.Username,
		"role":                 user.Role,
		"must_change_password": user.MustChangePassword,
	})
}

// handleChangePassword handles POST /api/auth/change-password
func (w *WebAPI) handleChangePassword(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	user, err := w.getUserFromRequest(req)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(rw).Encode(map[string]string{"error": "unauthorized"})
		return
	}

	var payload struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "invalid request body"})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(payload.OldPassword)); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(rw).Encode(map[string]string{"error": "current password is incorrect"})
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(payload.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(rw).Encode(map[string]string{"error": "failed to hash password"})
		return
	}

	user.PasswordHash = string(hash)
	user.MustChangePassword = false
	if err := w.db.UpdateUser(user.Id, user); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(rw).Encode(map[string]string{"error": "failed to update password"})
		return
	}

	clientIP := getClientIP(req)
	w.db.CreateAuditEntry(user.Username, "change_password", "Password changed", clientIP)

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]string{"message": "password changed successfully"})
}

// handleListUsers handles GET /api/users (admin only)
func (w *WebAPI) handleListUsers(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	users, err := w.db.ListUsers()
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(rw).Encode(map[string]string{"error": "failed to list users"})
		return
	}

	// Strip password hashes from response
	type safeUser struct {
		Id                 int    `json:"id"`
		Username           string `json:"username"`
		Role               string `json:"role"`
		CreatedAt          int64  `json:"created_at"`
		LastLogin          int64  `json:"last_login"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	safe := make([]safeUser, 0, len(users))
	for _, u := range users {
		safe = append(safe, safeUser{
			Id:                 u.Id,
			Username:           u.Username,
			Role:               u.Role,
			CreatedAt:          u.CreatedAt,
			LastLogin:          u.LastLogin,
			MustChangePassword: u.MustChangePassword,
		})
	}

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(safe)
}

// handleCreateUser handles POST /api/users (admin only)
func (w *WebAPI) handleCreateUser(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "invalid request body"})
		return
	}

	if payload.Username == "" || payload.Password == "" {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "username and password are required"})
		return
	}

	if payload.Role == "" {
		payload.Role = "operator"
	}
	if payload.Role != "admin" && payload.Role != "operator" && payload.Role != "viewer" {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "role must be admin, operator, or viewer"})
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(payload.Password), bcrypt.DefaultCost)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(rw).Encode(map[string]string{"error": "failed to hash password"})
		return
	}

	user, err := w.db.CreateUser(payload.Username, string(hash), payload.Role)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusConflict)
		json.NewEncoder(rw).Encode(map[string]string{"error": err.Error()})
		return
	}

	adminUser, _ := w.getUserFromRequest(req)
	adminName := "unknown"
	if adminUser != nil {
		adminName = adminUser.Username
	}
	clientIP := getClientIP(req)
	w.db.CreateAuditEntry(adminName, "create_user", fmt.Sprintf("Created user '%s' with role '%s'", user.Username, user.Role), clientIP)

	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusCreated)
	json.NewEncoder(rw).Encode(map[string]interface{}{
		"message":  "user created",
		"id":       user.Id,
		"username": user.Username,
		"role":     user.Role,
	})
}

// handleDeleteUser handles DELETE /api/users (admin only)
func (w *WebAPI) handleDeleteUser(rw http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodDelete {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload struct {
		Id int `json:"id"`
	}
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "invalid request body"})
		return
	}

	target, err := w.db.GetUserById(payload.Id)
	if err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusNotFound)
		json.NewEncoder(rw).Encode(map[string]string{"error": "user not found"})
		return
	}

	// Prevent deleting yourself
	currentUser, _ := w.getUserFromRequest(req)
	if currentUser != nil && currentUser.Id == target.Id {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(rw).Encode(map[string]string{"error": "cannot delete your own account"})
		return
	}

	if err := w.db.DeleteUser(payload.Id); err != nil {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(rw).Encode(map[string]string{"error": "failed to delete user"})
		return
	}

	adminName := "unknown"
	if currentUser != nil {
		adminName = currentUser.Username
	}
	clientIP := getClientIP(req)
	w.db.CreateAuditEntry(adminName, "delete_user", fmt.Sprintf("Deleted user '%s'", target.Username), clientIP)

	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]string{"message": "user deleted"})
}
