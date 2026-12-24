package worker

import (
	"errors"

	"github.com/kinginu/mado/internal/proto"
)

// A machine that serves browsers is a dedicated role (DESIGN §36.2): the containers
// run as the worker's uid and are driven over sockets that uid can reach, so any
// process of that uid could read a user's cookies or drive their logged-in tabs.
// Coding sessions run arbitrary approved commands as that uid, and the file viewer
// and project preparation read and write under the worker's roots; with [browser]
// enabled they are refused unless allow_coding_sessions says otherwise. Chats and
// jobs stay: they run Claude Code with no built-in tools (--tools ""), only the
// hub's tools, so no local command or file read.

// errBrowserOnly is the text a refused coding session or file request shows.
var errBrowserOnly = errors.New("this machine serves browsers and runs no coding sessions and no file access " +
	"([browser] allow_coding_sessions in its worker.toml); use another machine")

// browserOnly reports the dedicated role.
func (c *Config) browserOnly() bool {
	return c != nil && c.Browser.Enabled && !c.Browser.AllowCodingSessions
}

// sessionRoots are the project roots the worker offers: none in the dedicated role.
func (c *Config) sessionRoots() []string {
	if c.browserOnly() {
		return nil
	}
	return c.ProjectRoots
}

// localCodeRefused is the error of a start_session the role refuses (a coding
// session: neither a chat nor a job), nil otherwise.
func (c *Config) localCodeRefused(m *proto.StartSession) error {
	if c.browserOnly() && m.Chat == nil && m.Job == nil {
		return errBrowserOnly
	}
	return nil
}

// fsRefused answers an fs frame in the dedicated role.
func fsRefused(requestID string) *proto.FSResult {
	return &proto.FSResult{RequestID: requestID, Error: errBrowserOnly.Error(), Code: proto.FSCodeForbidden}
}
