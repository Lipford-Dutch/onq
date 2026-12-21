package web

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Lipford-Dutch/onq/internal/users"
)

// errNoAccounts is what a change says when the UI has no accounts file.
var errNoAccounts = errors.New("accounts are kept by onq serve; this UI has no users.yaml")

// update changes the accounts.
func (s *server) update(change func(*users.Set) error) (*users.Set, error) {
	if s.Users == nil {
		return nil, errNoAccounts
	}
	return s.Users.Update(change)
}

// changeFailed shows why a change to the accounts was refused.
func (s *server) changeFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, users.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no account %q.", r.PathValue("name")), nil)
	case errors.Is(err, users.ErrLastAdmin):
		s.fail(w, r, http.StatusConflict, "Not changed", "The account was not changed: "+err.Error()+".", nil)
	case errors.Is(err, users.ErrExists):
		s.fail(w, r, http.StatusConflict, "Not changed", "The account was not added: "+err.Error()+".", nil)
	case errors.Is(err, errNoAccounts):
		s.fail(w, r, http.StatusConflict, "Not changed", "The account was not changed: "+err.Error()+".", nil)
	default:
		s.fail(w, r, http.StatusBadRequest, "Not changed", "The account was not changed: "+err.Error()+".", nil)
	}
}

type profilePage struct {
	base
	HasAccount bool
	Name       string
	Display    string
	Role       string
	Done       string // display or password: what was just saved
	Problem    string
}

// profile is GET /profile: the account's display name and a new password.
func (s *server) profile(w http.ResponseWriter, r *http.Request) {
	s.profilePage(w, r, http.StatusOK, "")
}

func (s *server) profilePage(w http.ResponseWriter, r *http.Request, code int, problem string) {
	id := s.who(r)
	p := profilePage{base: s.base(w, r, "profile"), Role: string(id.role), Problem: problem}
	if a, ok := s.accounts().Get(id.account); ok && id.account != "" {
		p.HasAccount, p.Name, p.Display = true, s.clean(a.Name), s.clean(a.Display)
	}
	if d := r.URL.Query().Get("done"); d == "display" || d == "password" {
		p.Done = d
	}
	s.page(w, code, "profile", p)
}

// saveProfile is POST /profile: a new display name.
func (s *server) saveProfile(w http.ResponseWriter, r *http.Request) {
	id := s.who(r)
	if id.account == "" {
		s.profilePage(w, r, http.StatusConflict, "There is no account to change: this login is not an account.")
		return
	}
	set, err := s.update(func(set *users.Set) error { return set.SetDisplay(id.account, r.PostFormValue("display")) })
	if err != nil {
		s.profilePage(w, r, http.StatusBadRequest, "The display name was not saved: "+err.Error()+".")
		return
	}
	s.keepSession(id, set)
	http.Redirect(w, r, "/profile?done=display", http.StatusSeeOther)
}

// changePassword is POST /profile/password: the current password and a new
// one. Every other session of the account ends; this one goes on.
func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	id := s.who(r)
	if id.account == "" {
		s.profilePage(w, r, http.StatusConflict, "There is no account to change: this login is not an account.")
		return
	}
	done := s.startCheck(r.Context())
	if done == nil {
		w.Header().Set("Retry-After", "5")
		s.profilePage(w, r, http.StatusServiceUnavailable, tooBusy)
		return
	}
	defer done()
	addr, now := s.clientAddr(r), s.Now()
	wait, finish := s.lockout.ReserveFor(addr, id.account, now)
	if wait > 0 {
		done()
		secs := max(int(wait.Round(time.Second)/time.Second), 1)
		w.Header().Set("Retry-After", fmt.Sprint(secs))
		s.profilePage(w, r, http.StatusTooManyRequests, fmt.Sprintf("Too many wrong passwords from this address. Try again in %ds.", secs))
		return
	}
	_, ok := s.accounts().Verify(id.account, r.PostFormValue("current"))
	done()
	if !ok {
		finish(false)
		s.profilePage(w, r, http.StatusUnauthorized, "The current password is not right, so the password was not changed.")
		return
	}
	finish(true)
	if r.PostFormValue("new") != r.PostFormValue("again") {
		s.profilePage(w, r, http.StatusBadRequest, "The two new passwords differ, so the password was not changed.")
		return
	}
	set, err := s.update(func(set *users.Set) error { return set.SetPassword(id.account, r.PostFormValue("new")) })
	if err != nil {
		s.profilePage(w, r, http.StatusBadRequest, "The password was not changed: "+err.Error()+".")
		return
	}
	s.keepSession(id, set)
	http.Redirect(w, r, "/profile?done=password", http.StatusSeeOther)
}

// keepSession moves the request's own session to its account as changed.
func (s *server) keepSession(id identity, set *users.Set) {
	if a, ok := set.Get(id.account); ok && id.token != "" {
		s.sessions.restamp(id.token, stamp(a))
	}
}

type userRow struct {
	Name, Display, Role string
	Self                bool
}

type usersPage struct {
	base
	Users     []userRow
	Roles     []string
	First     bool // no account yet: adding one retires the shared password
	Shared    bool // logged in with the shared password
	Available bool // there is a users.yaml to change
	Problem   string
	Name      string // the add form, kept after a refusal
	Display   string
	Role      string
}

// usersPage is GET /users: every account, and forms to add and change them.
func (s *server) usersPage(w http.ResponseWriter, r *http.Request) {
	s.showUsers(w, r, http.StatusOK, "")
}

func (s *server) showUsers(w http.ResponseWriter, r *http.Request, code int, problem string) {
	id := s.who(r)
	set := s.accounts()
	p := usersPage{
		base: s.base(w, r, "users"), First: set.Len() == 0, Shared: s.Password != "" && set.Len() == 0,
		Available: s.Users != nil, Problem: problem, Role: string(users.Viewer),
	}
	for _, role := range users.Roles {
		p.Roles = append(p.Roles, string(role))
	}
	if p.First {
		p.Roles, p.Role = []string{string(users.Admin)}, string(users.Admin)
	}
	if problem != "" {
		p.Name, p.Display = s.clean(r.PostFormValue("name")), s.clean(r.PostFormValue("display"))
		if users.Role(r.PostFormValue("role")).Valid() && !p.First {
			p.Role = r.PostFormValue("role")
		}
	}
	for _, a := range set.List() {
		p.Users = append(p.Users, userRow{Name: s.clean(a.Name), Display: s.clean(a.Display), Role: string(a.Role), Self: a.Name == id.account})
	}
	s.page(w, code, "users", p)
}

// addUser is POST /users.
func (s *server) addUser(w http.ResponseWriter, r *http.Request) {
	if s.Users == nil {
		s.showUsers(w, r, http.StatusConflict, errNoAccounts.Error()+".")
		return
	}
	_, err := s.update(func(set *users.Set) error {
		return set.Add(r.PostFormValue("name"), r.PostFormValue("display"), users.Role(r.PostFormValue("role")), r.PostFormValue("password"))
	})
	if err != nil {
		s.showUsers(w, r, http.StatusBadRequest, "The account was not added: "+err.Error()+".")
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

// setUserRole is POST /users/<name>/role.
func (s *server) setUserRole(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.update(func(set *users.Set) error { return set.SetRole(name, users.Role(r.PostFormValue("role"))) }); err != nil {
		s.changeFailed(w, r, err)
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

// setUserPassword is POST /users/<name>/password: an admin sets a new
// password, which ends that account's sessions.
func (s *server) setUserPassword(w http.ResponseWriter, r *http.Request) {
	id, name := s.who(r), r.PathValue("name")
	set, err := s.update(func(set *users.Set) error { return set.SetPassword(name, r.PostFormValue("password")) })
	if err != nil {
		s.changeFailed(w, r, err)
		return
	}
	if name == id.account {
		s.keepSession(id, set)
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

type removePage struct {
	base
	Name, Display, Role string
	Self                bool
}

// removeUserForm is GET /users/<name>/remove: it asks first.
func (s *server) removeUserForm(w http.ResponseWriter, r *http.Request) {
	a, ok := s.accounts().Get(r.PathValue("name"))
	if !ok {
		s.changeFailed(w, r, users.ErrNotFound)
		return
	}
	s.page(w, http.StatusOK, "user-remove", removePage{
		base: s.base(w, r, "users"), Name: s.clean(a.Name), Display: s.clean(a.Display), Role: string(a.Role),
		Self: a.Name == s.who(r).account,
	})
}

// removeUser is POST /users/<name>/remove.
func (s *server) removeUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.update(func(set *users.Set) error { return set.Remove(name) }); err != nil {
		s.changeFailed(w, r, err)
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}
