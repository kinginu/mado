package kb

import "database/sql"

// Schema is the knowledge base's part of the hub database (DESIGN §33.4). Times are
// Unix milliseconds. Every table carries user_id and every query filters by it.
const Schema = `
CREATE TABLE IF NOT EXISTS kb_items(user_id TEXT NOT NULL, id TEXT NOT NULL, ja TEXT NOT NULL DEFAULT '',
  en TEXT NOT NULL DEFAULT '', gloss_ja TEXT NOT NULL DEFAULT '', gloss_en TEXT NOT NULL DEFAULT '',
  home_map TEXT NOT NULL DEFAULT '', meta TEXT NOT NULL DEFAULT '{}', created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, id));
CREATE TABLE IF NOT EXISTS kb_item_edits(id INTEGER PRIMARY KEY, user_id TEXT NOT NULL, item_id TEXT NOT NULL,
  at INTEGER NOT NULL, actor_kind TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '',
  old TEXT NOT NULL, new TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS kb_item_edits_item ON kb_item_edits(user_id, item_id, at);

CREATE TABLE IF NOT EXISTS kb_maps(user_id TEXT NOT NULL, id TEXT NOT NULL, title_ja TEXT NOT NULL DEFAULT '',
  title_en TEXT NOT NULL DEFAULT '', root_item TEXT NOT NULL DEFAULT '', arrangement TEXT NOT NULL DEFAULT 'hybrid',
  state TEXT NOT NULL DEFAULT 'draft', edition INTEGER NOT NULL DEFAULT 1, hues TEXT NOT NULL DEFAULT '{}',
  layout TEXT NOT NULL DEFAULT '{}', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  frozen_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id, id));

CREATE TABLE IF NOT EXISTS kb_placements(user_id TEXT NOT NULL, map_id TEXT NOT NULL, item_id TEXT NOT NULL,
  parent TEXT NOT NULL DEFAULT '', ord INTEGER NOT NULL DEFAULT 0, grp TEXT NOT NULL DEFAULT 'plain',
  axis_ja TEXT NOT NULL DEFAULT '', axis_en TEXT NOT NULL DEFAULT '', trait_ja TEXT NOT NULL DEFAULT '',
  trait_en TEXT NOT NULL DEFAULT '', expect INTEGER NOT NULL DEFAULT 0, region TEXT NOT NULL DEFAULT '',
  block TEXT NOT NULL DEFAULT '', depth INTEGER NOT NULL DEFAULT 0, row INTEGER, col INTEGER, indent INTEGER,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, map_id, item_id));
CREATE INDEX IF NOT EXISTS kb_placements_parent ON kb_placements(user_id, map_id, parent, ord);
CREATE INDEX IF NOT EXISTS kb_placements_item ON kb_placements(user_id, item_id);

CREATE TABLE IF NOT EXISTS kb_map_regions(user_id TEXT NOT NULL, map_id TEXT NOT NULL, region TEXT NOT NULL,
  side TEXT NOT NULL DEFAULT '', ord INTEGER NOT NULL DEFAULT 0, row INTEGER NOT NULL DEFAULT 0,
  col INTEGER NOT NULL DEFAULT 0, rows INTEGER NOT NULL DEFAULT 0, cols INTEGER NOT NULL DEFAULT 0,
  shape TEXT NOT NULL DEFAULT '[]', reserved_rows INTEGER NOT NULL DEFAULT 0, used_rows INTEGER NOT NULL DEFAULT 0,
  overflow INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id, map_id, region));

CREATE TABLE IF NOT EXISTS kb_map_links(user_id TEXT NOT NULL, map_id TEXT NOT NULL, from_item TEXT NOT NULL,
  to_item TEXT NOT NULL, ja TEXT NOT NULL DEFAULT '', en TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, map_id, from_item, to_item));
CREATE INDEX IF NOT EXISTS kb_map_links_to ON kb_map_links(user_id, to_item);
CREATE INDEX IF NOT EXISTS kb_map_links_from ON kb_map_links(user_id, from_item);

CREATE TABLE IF NOT EXISTS kb_map_editions(user_id TEXT NOT NULL, map_id TEXT NOT NULL, edition INTEGER NOT NULL,
  arrangement TEXT NOT NULL, state TEXT NOT NULL, snapshot TEXT NOT NULL DEFAULT '{}', metrics TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL, decided_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id, map_id, edition));

CREATE TABLE IF NOT EXISTS kb_pages(user_id TEXT NOT NULL, id TEXT NOT NULL, path TEXT NOT NULL, title TEXT NOT NULL,
  type TEXT NOT NULL, html TEXT NOT NULL, version INTEGER NOT NULL, label TEXT NOT NULL DEFAULT 'normal',
  lead TEXT NOT NULL DEFAULT '', item TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, id));
CREATE UNIQUE INDEX IF NOT EXISTS kb_pages_path ON kb_pages(user_id, path);

CREATE TABLE IF NOT EXISTS kb_page_versions(user_id TEXT NOT NULL, page_id TEXT NOT NULL, version INTEGER NOT NULL,
  html TEXT NOT NULL, author_kind TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '', changed TEXT NOT NULL DEFAULT '[]', at INTEGER NOT NULL,
  PRIMARY KEY(user_id, page_id, version));

CREATE TABLE IF NOT EXISTS kb_sections(rid INTEGER PRIMARY KEY, user_id TEXT NOT NULL, page_id TEXT NOT NULL,
  section_id TEXT NOT NULL, parent TEXT NOT NULL DEFAULT '', ord INTEGER NOT NULL, depth INTEGER NOT NULL DEFAULT 0,
  role TEXT NOT NULL, items TEXT NOT NULL DEFAULT '', heading TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL,
  hash TEXT NOT NULL DEFAULT '', html TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '',
  UNIQUE(user_id, page_id, section_id));
CREATE VIRTUAL TABLE IF NOT EXISTS kb_sections_fts USING fts5(heading, text, content='kb_sections', content_rowid='rid', tokenize='trigram');
CREATE TRIGGER IF NOT EXISTS kb_sections_ai AFTER INSERT ON kb_sections BEGIN
  INSERT INTO kb_sections_fts(rowid, heading, text) VALUES (new.rid, new.heading, new.text);
END;
CREATE TRIGGER IF NOT EXISTS kb_sections_ad AFTER DELETE ON kb_sections BEGIN
  INSERT INTO kb_sections_fts(kb_sections_fts, rowid, heading, text) VALUES ('delete', old.rid, old.heading, old.text);
END;
CREATE TRIGGER IF NOT EXISTS kb_sections_au AFTER UPDATE OF heading, text ON kb_sections BEGIN
  INSERT INTO kb_sections_fts(kb_sections_fts, rowid, heading, text) VALUES ('delete', old.rid, old.heading, old.text);
  INSERT INTO kb_sections_fts(rowid, heading, text) VALUES (new.rid, new.heading, new.text);
END;

CREATE TABLE IF NOT EXISTS kb_item_links(user_id TEXT NOT NULL, item_id TEXT NOT NULL, page_id TEXT NOT NULL,
  section_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(user_id, item_id, page_id, section_id));
CREATE INDEX IF NOT EXISTS kb_item_links_page ON kb_item_links(user_id, page_id);

CREATE TABLE IF NOT EXISTS kb_refs(user_id TEXT NOT NULL, page_id TEXT NOT NULL, section_id TEXT NOT NULL,
  kind TEXT NOT NULL, ref TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', PRIMARY KEY(user_id, page_id, section_id, kind, ref));
CREATE INDEX IF NOT EXISTS kb_refs_ref ON kb_refs(user_id, kind, ref);

CREATE TABLE IF NOT EXISTS kb_attachments(user_id TEXT NOT NULL, page_id TEXT NOT NULL, name TEXT NOT NULL,
  file_id TEXT NOT NULL, mime TEXT NOT NULL, size INTEGER NOT NULL, sha256 TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, PRIMARY KEY(user_id, page_id, name));

CREATE TABLE IF NOT EXISTS kb_sessions(user_id TEXT NOT NULL, session_id TEXT NOT NULL, source TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '', actor_kind TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', provider TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL DEFAULT 0, ended_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id, session_id));

CREATE TABLE IF NOT EXISTS kb_events(id INTEGER PRIMARY KEY, user_id TEXT NOT NULL, page_id TEXT NOT NULL DEFAULT '',
  map_id TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL, actor_kind TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '', summary TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS kb_events_page ON kb_events(user_id, page_id, at);
CREATE INDEX IF NOT EXISTS kb_events_session ON kb_events(user_id, session_id, at);
CREATE INDEX IF NOT EXISTS kb_events_map ON kb_events(user_id, map_id, at) WHERE map_id != '';
CREATE TABLE IF NOT EXISTS kb_event_sections(event_id INTEGER NOT NULL, user_id TEXT NOT NULL, page_id TEXT NOT NULL,
  section_id TEXT NOT NULL, PRIMARY KEY(event_id, section_id));
CREATE INDEX IF NOT EXISTS kb_event_sections_section ON kb_event_sections(user_id, page_id, section_id);

CREATE TABLE IF NOT EXISTS kb_read_marks(user_id TEXT NOT NULL, page_id TEXT NOT NULL, section_id TEXT NOT NULL,
  version INTEGER NOT NULL, state TEXT NOT NULL, at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, page_id, section_id));
CREATE INDEX IF NOT EXISTS kb_read_marks_sync ON kb_read_marks(user_id, updated_at);
CREATE TABLE IF NOT EXISTS kb_understanding(user_id TEXT NOT NULL, item_id TEXT NOT NULL, level TEXT NOT NULL,
  at INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, item_id));
CREATE INDEX IF NOT EXISTS kb_understanding_sync ON kb_understanding(user_id, updated_at);
CREATE TABLE IF NOT EXISTS kb_positions(user_id TEXT NOT NULL, page_id TEXT NOT NULL, section_id TEXT NOT NULL,
  offset REAL NOT NULL DEFAULT 0, at INTEGER NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, page_id));
CREATE INDEX IF NOT EXISTS kb_positions_sync ON kb_positions(user_id, updated_at);
CREATE TABLE IF NOT EXISTS kb_bookmarks(user_id TEXT NOT NULL, page_id TEXT NOT NULL, section_id TEXT NOT NULL,
  active INTEGER NOT NULL, note TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, page_id, section_id));
CREATE INDEX IF NOT EXISTS kb_bookmarks_sync ON kb_bookmarks(user_id, updated_at);

CREATE TABLE IF NOT EXISTS kb_type_labels(user_id TEXT NOT NULL, type TEXT NOT NULL, label TEXT NOT NULL,
  updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, type));
CREATE TABLE IF NOT EXISTS kb_branch_labels(user_id TEXT NOT NULL, map_id TEXT NOT NULL, item_id TEXT NOT NULL,
  label TEXT NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, map_id, item_id));
CREATE TABLE IF NOT EXISTS kb_session_scopes(user_id TEXT NOT NULL, session_id TEXT NOT NULL, scope TEXT NOT NULL,
  maps TEXT NOT NULL DEFAULT '[]', types TEXT NOT NULL DEFAULT '[]', updated_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, session_id));
CREATE TABLE IF NOT EXISTS kb_provider_rules(user_id TEXT NOT NULL, provider TEXT NOT NULL, subject_kind TEXT NOT NULL,
  subject TEXT NOT NULL, effect TEXT NOT NULL, updated_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, provider, subject_kind, subject));
`

// Migrate creates the knowledge tables in the hub database, then runs the statements
// the tracks registered with AddSchema (a duplicate column is ignored).
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(Schema); err != nil {
		return err
	}
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil && !isDuplicateColumn(err) {
			return err
		}
	}
	return nil
}

var migrations []string

// AddSchema registers idempotent statements (CREATE ... IF NOT EXISTS, ALTER TABLE ADD
// COLUMN) from a track's own file, in an init function, so no track edits this file.
func AddSchema(stmts ...string) { migrations = append(migrations, stmts...) }
