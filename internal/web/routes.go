package web

import (
	"net/http"

	"github.com/Lipford-Dutch/onq/internal/users"
)

// level is the least a request needs to reach a route. The zero value is
// no level at all, so a route added without one fails at New.
type level int

const (
	unset  level = iota
	public       // anyone, logged in or not
	viewer       // reads workflows and runs, sets the theme, has a profile
	editor       // also fires, re-runs, and creates, edits and deletes workflows
	admin        // also manages secrets and accounts
)

func levelOf(r users.Role) level {
	switch r {
	case users.Viewer:
		return viewer
	case users.Editor:
		return editor
	case users.Admin:
		return admin
	}
	return public
}

// route is one entry of the permission table.
type route struct {
	pattern string
	least   level
	handle  http.HandlerFunc
}

// routes is the permission table: every route the UI answers and the
// least role it needs. It is the one place permissions are decided; New
// registers nothing else.
func (s *server) routes() []route {
	return []route{
		{"GET /static/", public, staticHandler().ServeHTTP},
		{"GET /login", public, s.loginForm},
		{"POST /login", public, s.logIn},
		{"POST /logout", public, s.logOut},

		{"GET /{$}", viewer, s.workflows},
		{"GET /workflows/{slug}", viewer, s.workflow},
		{"GET /runs", viewer, s.runs},
		{"GET /runs/{id}", viewer, s.run},
		{"POST /theme", viewer, s.setTheme},
		{"GET /profile", viewer, s.profile},
		{"POST /profile", viewer, s.saveProfile},
		{"POST /profile/password", viewer, s.changePassword},
		{"/", viewer, s.notFound},

		{"POST /workflows/{slug}/run", editor, s.fire},
		{"POST /workflows/{slug}/dry-run", editor, s.dryRun},
		{"POST /workflows/{slug}/toggle", editor, s.workflowToggle},
		{"POST /runs/{id}/rerun", editor, s.rerun},
		{"POST /runs/{id}/cancel", editor, s.cancelRun},
		{"GET /new", editor, s.workflowNew},
		{"POST /workflows", editor, s.workflowCreate},
		{"GET /workflows/{slug}/edit", editor, s.workflowEdit},
		{"POST /workflows/{slug}/edit", editor, s.workflowSave},
		{"GET /workflows/{slug}/delete", editor, s.workflowDeleteAsk},
		{"POST /workflows/{slug}/delete", editor, s.workflowDelete},

		{"GET /settings", editor, s.settings},
		{"POST /settings/secrets", admin, s.changeSecret},
		{"GET /settings/secrets/{name}/delete", admin, s.deleteSecretAsk},
		{"GET /tokens", admin, s.tokensPage},
		{"POST /tokens", admin, s.createToken},
		{"POST /tokens/{id}/revoke", admin, s.revokeToken},
		{"GET /users", admin, s.usersPage},
		{"POST /users", admin, s.addUser},
		{"POST /users/{name}/role", admin, s.setUserRole},
		{"POST /users/{name}/password", admin, s.setUserPassword},
		{"GET /users/{name}/remove", admin, s.removeUserForm},
		{"POST /users/{name}/remove", admin, s.removeUser},
	}
}

// register puts each route on mux behind its permission check. A route
// with no stated role panics, failing the tests.
func (s *server) register(mux *http.ServeMux, routes []route) {
	for _, rt := range routes {
		if rt.least == unset {
			panic("web: no role stated for " + rt.pattern)
		}
		mux.Handle(rt.pattern, s.allow(rt.least, rt.handle))
	}
}

// mayEdit reports whether the page may offer to create, edit and delete
// workflows: the server can, and the request's role may (the table says
// the same for the routes themselves).
func (s *server) mayEdit(r *http.Request) bool {
	return s.editor() != nil && s.who(r).level() >= editor
}
