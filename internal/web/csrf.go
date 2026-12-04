package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
)

// csrfCookie holds the token that every form repeats (a double-submit
// token). A form from another site cannot read the cookie, so it cannot
// repeat it.
const csrfCookie = "onq_csrf"

// csrfField is the form field that repeats the cookie.
const csrfField = "csrf"

// token returns the request's token, setting a new cookie when it has none.
func (s *server) token(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(csrfCookie); err == nil && len(c.Value) >= 32 {
		return c.Value
	}
	b := make([]byte, 32)
	rand.Read(b)
	t := base64.RawURLEncoding.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{
		Name: csrfCookie, Value: t, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.secure(r),
	})
	return t
}

// checkPost refuses any request that changes state unless it comes from
// this origin (Sec-Fetch-Site or Origin, as browsers send them) and its
// form repeats the token cookie. Neither check needs JavaScript.
func (s *server) checkPost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPayload+4096)
		if err := r.ParseForm(); err != nil {
			s.fail(w, r, http.StatusRequestEntityTooLarge, "Refused", "The form could not be read; a request body may be at most 1 MiB.", nil)
			return
		}
		if err := s.csrf.Check(r); err != nil {
			s.refuse(w, r, "The form came from another site, so OnQ did not act on it.")
			return
		}
		c, err := r.Cookie(csrfCookie)
		sent := r.PostFormValue(csrfField)
		if err != nil || sent == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(sent)) != 1 {
			s.refuse(w, r, "The form is out of date or lacks its token, so OnQ did not act on it. Reload the page and try again.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) refuse(w http.ResponseWriter, r *http.Request, msg string) {
	s.fail(w, r, http.StatusForbidden, "Refused", msg, nil)
}
