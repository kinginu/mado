package hub

// The knowledge pages of the SPA (DESIGN §33.12); ui/app.js routes the same list.
func init() {
	shellRoutes = append(shellRoutes, "GET /kb", "GET /kb/pages/{id}", "GET /kb/maps/{id}", "GET /kb/reading",
		"GET /kb/links", "GET /kb/sessions/{id}")
}
