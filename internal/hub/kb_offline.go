package hub

// The offline track (DESIGN §33.22) needs no API route of its own: the pages and maps
// lists carry every version and update time, so a sync asks two lists and then only what
// changed. It adds the settings view to the SPA's pages; ui/app.js routes the same path.
func init() {
	shellRoutes = append(shellRoutes, "GET /kb/offline")
}
