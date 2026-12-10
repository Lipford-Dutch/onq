package web

import (
	"net/http"
	"strings"
	"time"
)

const (
	themeCookie = "onq_theme"
	themeLife   = 365 * 24 * time.Hour
)

// readTheme reads the theme cookie: "light", "dark", or "" (follow system).
func readTheme(r *http.Request) string {
	c, err := r.Cookie(themeCookie)
	if err != nil {
		return ""
	}
	if c.Value == "light" || c.Value == "dark" {
		return c.Value
	}
	return ""
}

// themeControl describes the active theme and the next choice in the cycle
// system -> light -> dark -> system.
type themeControl struct {
	Current   string // "", "light", or "dark"
	Label     string // "System", "Light", or "Dark"
	Icon      string // "monitor", "sun", or "moon"
	Next      string // "light", "dark", or "system"
	NextLabel string // "Light", "Dark", or "System"
}

func themeFor(current string) themeControl {
	switch current {
	case "light":
		return themeControl{Current: "light", Label: "Light", Icon: "sun", Next: "dark", NextLabel: "Dark"}
	case "dark":
		return themeControl{Current: "dark", Label: "Dark", Icon: "moon", Next: "system", NextLabel: "System"}
	default:
		return themeControl{Current: "", Label: "System", Icon: "monitor", Next: "light", NextLabel: "Light"}
	}
}

// setTheme is POST /theme: sets onq_theme to light or dark, or clears it for
// system, then redirects back to a same-origin path.
func (s *server) setTheme(w http.ResponseWriter, r *http.Request) {
	choice := r.PostFormValue("theme")
	ck := &http.Cookie{
		Name:     themeCookie,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.secure(r),
	}
	if choice == "light" || choice == "dark" {
		ck.Value = choice
		ck.MaxAge = int(themeLife / time.Second)
	} else {
		ck.Value = ""
		ck.MaxAge = -1
	}
	http.SetCookie(w, ck)
	http.Redirect(w, r, safeReturnPath(r.PostFormValue("return")), http.StatusSeeOther)
}

// safeReturnPath keeps return paths same-origin and maps POST-only paths back
// to their corresponding GET pages so POST /theme never redirects to a 404.
func safeReturnPath(raw string) string {
	p := localPath(raw)
	pathOnly := p
	if i := strings.IndexByte(p, '?'); i >= 0 {
		pathOnly = p[:i]
	}
	switch pathOnly {
	case "/workflows":
		return "/new"
	case "/profile/password":
		return "/profile"
	}
	if strings.HasPrefix(pathOnly, "/workflows/") {
		if base, ok := strings.CutSuffix(pathOnly, "/run"); ok && base != "/workflows" {
			return base
		}
		if base, ok := strings.CutSuffix(pathOnly, "/toggle"); ok && base != "/workflows" {
			return base
		}
	}
	if strings.HasPrefix(pathOnly, "/runs/") {
		if base, ok := strings.CutSuffix(pathOnly, "/rerun"); ok && base != "/runs" {
			return base
		}
		if base, ok := strings.CutSuffix(pathOnly, "/cancel"); ok && base != "/runs" {
			return base
		}
	}
	if strings.HasPrefix(pathOnly, "/users/") {
		if strings.HasSuffix(pathOnly, "/role") || strings.HasSuffix(pathOnly, "/password") {
			return "/users"
		}
	}
	return p
}
