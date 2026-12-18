package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// Toutes les tables de mesure partagent la meme forme et la meme
// colonne temporelle "bucket" (epoch en secondes), ce qui permet
// d'utiliser un seul jeu de fonctions pour la cascade d'agregation.
// samples porte une ligne par passe de mesure ; les tables roll_*
// portent une ligne par intervalle agrege.

type granularity struct {
	table string
	secs  int64
	keep  int64 // retention en secondes, 0 = illimite
}

var cascade = []granularity{
	{"samples", 0, 48 * 3600},
	{"roll_1m", 60, 365 * 86400},
	{"roll_5m", 300, 1095 * 86400},
	{"roll_1h", 3600, 0},
	{"roll_1d", 86400, 0},
}

const configSchema = `
CREATE TABLE IF NOT EXISTS settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
  id            INTEGER PRIMARY KEY,
  email         TEXT NOT NULL UNIQUE,
  display_name  TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  role          TEXT NOT NULL CHECK (role IN ('master','admin','editor','viewer')),
  locale        TEXT NOT NULL DEFAULT 'fr',
  disabled      INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL,
  last_login_at INTEGER
);
CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  csrf       TEXT NOT NULL,
  ip         TEXT,
  user_agent TEXT,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_exp ON sessions(expires_at);
CREATE TABLE IF NOT EXISTS audit_log (
  id        INTEGER PRIMARY KEY,
  ts        INTEGER NOT NULL,
  user_id   INTEGER,
  email     TEXT,
  action    TEXT NOT NULL,
  entity    TEXT,
  entity_id TEXT,
  ip        TEXT
);
CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_log(ts);
CREATE TABLE IF NOT EXISTS probes (
  id           INTEGER PRIMARY KEY,
  slug         TEXT NOT NULL UNIQUE,
  name         TEXT NOT NULL,
  location     TEXT,
  token_hash   TEXT,
  local        INTEGER NOT NULL DEFAULT 0,
  enabled      INTEGER NOT NULL DEFAULT 1,
  last_seen_at INTEGER
);
-- Which targets a remote probe may measure. A probe that authenticates with
-- a token sees and writes these and nothing else, so enrolling one does not
-- hand it the whole target list. An empty assignment means an empty list,
-- which is the safe way round for something newly enrolled.
--
-- The local probe is deliberately absent from this table and unaffected by
-- it: it reaches the service through a Unix socket only a process on the
-- host can open, and restricting it would stop every existing instance
-- measuring anything.
-- The probes a target falls back to, in order, when the one that decides it
-- has gone quiet. Separate from probe_targets because being allowed to
-- measure a target and being next in line to decide it are different
-- questions: every backup must be assigned the target, but most probes
-- assigned a target are not backups for it.
CREATE TABLE IF NOT EXISTS target_backups (
  target_id INTEGER NOT NULL,
  pos       INTEGER NOT NULL,
  probe_id  INTEGER NOT NULL,
  PRIMARY KEY (target_id, pos)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS probe_targets (
  probe_id  INTEGER NOT NULL,
  target_id INTEGER NOT NULL,
  PRIMARY KEY (probe_id, target_id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS categories (
  id        INTEGER PRIMARY KEY,
  parent_id INTEGER REFERENCES categories(id) ON DELETE CASCADE,
  slug      TEXT NOT NULL,
  menu_fr   TEXT NOT NULL,
  menu_en   TEXT NOT NULL,
  position  INTEGER NOT NULL DEFAULT 0,
  public    INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS targets (
  id          INTEGER PRIMARY KEY,
  category_id INTEGER NOT NULL REFERENCES categories(id) ON DELETE CASCADE,
  slug        TEXT NOT NULL,
  title       TEXT NOT NULL,
  host        TEXT NOT NULL,
  proto       TEXT NOT NULL DEFAULT 'icmp',
  interval_s  INTEGER NOT NULL DEFAULT 60,
  packets     INTEGER NOT NULL DEFAULT 20,
  spacing_ms  INTEGER NOT NULL DEFAULT 500,
  timeout_ms  INTEGER NOT NULL DEFAULT 2000,
  public      INTEGER NOT NULL DEFAULT 1,
  enabled     INTEGER NOT NULL DEFAULT 1,
  note        TEXT,
  created_at  INTEGER NOT NULL,
  UNIQUE (category_id, slug)
);
CREATE TABLE IF NOT EXISTS events (
  id       INTEGER PRIMARY KEY,
  ts_start INTEGER NOT NULL,
  ts_end   INTEGER,
  kind     TEXT NOT NULL DEFAULT 'incident',
  title    TEXT NOT NULL,
  body     TEXT,
  scope    TEXT NOT NULL DEFAULT 'global',
  scope_id INTEGER,
  public   INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts_start);
`

const metricsSchemaTemplate = `
CREATE TABLE IF NOT EXISTS %s (
  target_id INTEGER NOT NULL,
  probe_id  INTEGER NOT NULL,
  bucket    INTEGER NOT NULL,
  sent      INTEGER NOT NULL,
  lost      INTEGER NOT NULL,
  cnt       INTEGER NOT NULL,
  min_us    REAL NOT NULL,
  max_us    REAL NOT NULL,
  sum_us    REAL NOT NULL,
  sumsq_us  REAL NOT NULL,
  sketch    BLOB NOT NULL,
  passes    INTEGER NOT NULL DEFAULT 0,
  down      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (target_id, probe_id, bucket)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_%s_bucket ON %s(bucket);
`

const metricsExtraSchema = `
CREATE TABLE IF NOT EXISTS target_addresses (
  target_id INTEGER NOT NULL,
  ip        TEXT NOT NULL,
  last_seen INTEGER NOT NULL,
  PRIMARY KEY (target_id, ip)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS fed_dc_samples (
  target_id INTEGER NOT NULL,
  check_id  TEXT NOT NULL,
  ts        INTEGER NOT NULL,
  sent      INTEGER NOT NULL,
  lost      INTEGER NOT NULL,
  cnt       INTEGER NOT NULL,
  med_us    REAL NOT NULL,
  PRIMARY KEY (target_id, ts)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS target_errors (
  target_id INTEGER PRIMARY KEY,
  ts        INTEGER NOT NULL,
  err       TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS live (
  target_id INTEGER NOT NULL,
  probe_id  INTEGER NOT NULL,
  ts        INTEGER NOT NULL,
  med_us    REAL NOT NULL,
  p95_us    REAL NOT NULL,
  loss_pct  REAL NOT NULL,
  PRIMARY KEY (target_id, probe_id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS raw_chunks (
  id         INTEGER PRIMARY KEY,
  probe_slug TEXT NOT NULL,
  ts_min     INTEGER NOT NULL,
  ts_max     INTEGER NOT NULL,
  location   TEXT NOT NULL,
  local_path TEXT,
  s3_key     TEXT,
  bytes      INTEGER NOT NULL,
  rows       INTEGER NOT NULL,
  sealed_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chunks_loc ON raw_chunks(location, ts_min);
CREATE TABLE IF NOT EXISTS upload_queue (
  chunk_id    INTEGER PRIMARY KEY,
  attempts    INTEGER NOT NULL DEFAULT 0,
  next_try_at INTEGER NOT NULL,
  last_error  TEXT
);
CREATE TABLE IF NOT EXISTS storage_stats (
  day           INTEGER PRIMARY KEY,
  local_bytes   INTEGER NOT NULL,
  s3_bytes      INTEGER NOT NULL,
  evicted_bytes INTEGER NOT NULL
);
`

type Store struct {
	cfg *sql.DB
	mx  *sql.DB // lectures (interface, API) : pool de connexions
	mxw *sql.DB // ecritures : une connexion dediee, jamais prise par une lecture

	targetsChanged chan struct{}
	gen            atomic.Int64 // incremente a chaque changement de cibles ou categories

	// dc holds the targets whose measurements are diverted away from the
	// cascade because they belong to a peer's double-check. In memory
	// because the write path is on metrics.db and the list on config.db.
	dc *dcSet
}

func dsn(path string) string {
	return "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(ON)"
}

func OpenStore(dir string) (*Store, error) {
	cfg, err := sql.Open("sqlite", dsn(filepath.Join(dir, "config.db")))
	if err != nil {
		return nil, err
	}
	cfg.SetMaxOpenConns(4)
	if _, err := cfg.Exec(configSchema); err != nil {
		return nil, fmt.Errorf("schema config: %w", err)
	}
	if _, err := cfg.Exec(breakdownSchema); err != nil {
		return nil, fmt.Errorf("schema tcp_breakdown: %w", err)
	}
	if _, err := cfg.Exec(maintenanceSchema); err != nil {
		return nil, fmt.Errorf("schema maintenances: %w", err)
	}
	if err := migrateAPIKeys(cfg); err != nil {
		return nil, fmt.Errorf("schema api_keys: %w", err)
	}
	addColumn(cfg, "targets", "family INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "port INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "pin_ip TEXT NOT NULL DEFAULT ''")
	addColumn(cfg, "targets", "alerts_off INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "archived_at INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "trace_hours INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "hide_host INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "keep_days INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "loss_warn REAL NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "loss_crit REAL NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "lat_factor REAL NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "cert_off INTEGER NOT NULL DEFAULT 0")
	// Marks a temporary target created for a peer's double-check. Non
	// empty means its measurements are diverted before the cascade and it
	// is kept off every page but the double-check one.
	addColumn(cfg, "targets", "dc_check TEXT NOT NULL DEFAULT ''")
	// Parametres de categorie : liaison dynamique. Une valeur non nulle ici
	// s'applique a toutes les cibles de la categorie qui n'en declarent pas
	// une elle-meme, et un changement les suit toutes immediatement.
	for _, c := range []string{
		"interval_s INTEGER NOT NULL DEFAULT 0",
		"packets INTEGER NOT NULL DEFAULT 0",
		"spacing_ms INTEGER NOT NULL DEFAULT 0",
		"timeout_ms INTEGER NOT NULL DEFAULT 0",
		"keep_days INTEGER NOT NULL DEFAULT 0",
		"trace_hours INTEGER NOT NULL DEFAULT 0",
		"loss_warn REAL NOT NULL DEFAULT 0",
		"loss_crit REAL NOT NULL DEFAULT 0",
		"lat_factor REAL NOT NULL DEFAULT 0",
	} {
		addColumn(cfg, "categories", c)
	}
	addColumn(cfg, "targets", "retention_active INTEGER NOT NULL DEFAULT 0")
	if _, err := cfg.Exec(categoryRetentionSchema); err != nil {
		return nil, fmt.Errorf("category retention: %w", err)
	}
	// Where a probe measures from, in two columns rather than one. seen_address
	// is what the service observes when the probe connects, which is right
	// without anyone filling anything in; address is what the operator states,
	// for the cases the observation gets wrong — a probe behind NAT, or an
	// instance behind a reverse proxy, where what arrives is the proxy. The
	// stated one wins when it is set, so the automatic case stays automatic
	// and the awkward case stays repairable.
	// Which probe decides this target's status, and receives the traceroute
	// and immediate-check requests made for it. Zero means the instance's own
	// local probe, which is what every target has until someone chooses
	// otherwise — so an instance that never enrols a remote probe behaves
	// exactly as it did before this column existed.
	addColumn(cfg, "targets", "primary_probe_id INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "targets", "dns_name TEXT NOT NULL DEFAULT ''")
	addColumn(cfg, "targets", "dns_type TEXT NOT NULL DEFAULT ''")
	addColumn(cfg, "targets", "http_path TEXT NOT NULL DEFAULT ''")
	addColumn(cfg, "targets", "http_scheme TEXT NOT NULL DEFAULT ''")
	// When this probe was last reported as silent, so that going quiet wakes
	// somebody once rather than every minute. Cleared the moment it reports
	// again, which is also what sends the notice that it is back.
	addColumn(cfg, "probes", "silent_notified_at INTEGER NOT NULL DEFAULT 0")
	// A probe set to measure every target, rather than an explicit list. It
	// exists because the explicit list does not survive a growing instance:
	// a target created later is measured by no remote probe until every
	// probe's list is updated by hand, which at fifty probes is fifty edits
	// for one new target. Reported by @mayssa-bm in #93.
	addColumn(cfg, "probes", "all_targets INTEGER NOT NULL DEFAULT 0")
	// When this probe last went from silent back to reporting. A probe that
	// has just returned is not yet trusted with the targets it decides: see
	// probeReclaimAfter.
	addColumn(cfg, "probes", "reporting_since INTEGER NOT NULL DEFAULT 0")
	addColumn(cfg, "probes", "address TEXT NOT NULL DEFAULT ''")
	addColumn(cfg, "probes", "seen_address TEXT NOT NULL DEFAULT ''")
	// Rows written before the protocol was validated. An empty one has always
	// been measured with ICMP, so this records what was already happening
	// rather than changing it; anything else is left alone and surfaces as an
	// error on its next pass, because quietly turning it into ICMP would
	// repeat the defect this fixes.
	cfg.Exec(`UPDATE targets SET proto='icmp' WHERE TRIM(COALESCE(proto,''))=''`)
	cfg.Exec(`UPDATE targets SET proto=LOWER(TRIM(proto)) WHERE proto<>LOWER(TRIM(proto))`)
	migrateTCPPorts(cfg)
	migratePathEventScope(cfg)

	// Deux pools sur metrics.db : l'ecriture des mesures dispose de sa
	// propre connexion et ne fait jamais la queue derriere des lectures de
	// l'interface. En mode WAL, les lecteurs ne bloquent pas l'ecrivain.
	mxw, err := sql.Open("sqlite", dsn(filepath.Join(dir, "metrics.db")))
	if err != nil {
		return nil, err
	}
	mxw.SetMaxOpenConns(1)
	for _, g := range cascade {
		q := fmt.Sprintf(metricsSchemaTemplate, g.table, g.table, g.table)
		if _, err := mxw.Exec(q); err != nil {
			return nil, fmt.Errorf("schema %s: %w", g.table, err)
		}
		// Comptage des passes, pour la disponibilite. Les lignes ecrites
		// avant cette version restent a zero : une passe muette ne peut
		// pas etre deduite d'un total de paquets perdus, donc la
		// disponibilite ne couvre que la periode depuis la mise a jour,
		// ce que l'interface annonce plutot que de deviner.
		addColumn(mxw, g.table, "passes INTEGER NOT NULL DEFAULT 0")
		addColumn(mxw, g.table, "down INTEGER NOT NULL DEFAULT 0")
	}
	if _, err := mxw.Exec(metricsExtraSchema); err != nil {
		return nil, fmt.Errorf("schema metrics: %w", err)
	}
	if _, err := mxw.Exec(tracerouteSchema); err != nil {
		return nil, fmt.Errorf("schema traceroutes: %w", err)
	}
	mx, err := sql.Open("sqlite", dsn(filepath.Join(dir, "metrics.db")))
	if err != nil {
		return nil, err
	}
	mx.SetMaxOpenConns(8)
	return &Store{cfg: cfg, mx: mx, mxw: mxw, dc: &dcSet{m: map[int64]string{}},
		targetsChanged: make(chan struct{}, 1)}, nil
}

func (s *Store) Close() {
	if s.mxw != nil {
		s.mxw.Close()
	}
	if s.cfg != nil {
		s.cfg.Close()
	}
	if s.mx != nil {
		s.mx.Close()
	}
}

// ---------------------------------------------------------------- config

type Target struct {
	ID         int64  `json:"id"`
	CategoryID int64  `json:"category_id"`
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	Host       string `json:"host"`
	Proto      string `json:"proto"`
	IntervalS  int64  `json:"interval_s"`
	Packets    int    `json:"packets"`
	SpacingMs  int    `json:"spacing_ms"`
	TimeoutMs  int    `json:"timeout_ms"`
	Public     bool   `json:"public"`
	Enabled    bool   `json:"enabled"`
	// Family : 0 = automatique (adresse litterale, sinon IPv4 puis IPv6),
	// 4 = IPv4 seulement, 6 = IPv6 seulement.
	Family int `json:"family"`
	// Port : uniquement pour proto "tcp". 0 = port inclus dans Host
	// (ancienne forme "hote:port").
	Port int `json:"port"`
	// PinIP : adresse figee. Un nom qui tourne (pool.ntp.org) designe un
	// serveur different a chaque resolution ; figer l'adresse rend la
	// mesure comparable dans le temps.
	PinIP string `json:"pin_ip"`
	// AlertsOff : exception plutôt que reglage, pour qu'un champ absent
	// d'une requete laisse l'alerte active au lieu de la couper.
	AlertsOff bool `json:"alerts_off"`
	// ArchivedAt : une cible supprimee est archivee, pas effacee. Son
	// historique reste attache a elle, son nom redevient libre, et son
	// identifiant reste pris pour que la cible suivante n'herite pas de
	// ses mesures.
	ArchivedAt int64 `json:"archived_at,omitempty"`
	// TraceHours : releve du chemin de reference propre a cette cible,
	// en heures. 0 = valeur de l'instance (24 h par defaut).
	TraceHours int `json:"trace_hours,omitempty"`
	// HideHost : cible publique dont l'adresse reste privee. Utile pour un
	// tableau de bord destine a des clients, sans devoiler l'adressage.
	HideHost bool `json:"hide_host,omitempty"`
	// KeepDays : duree de conservation des mesures de cette cible, en
	// jours. 0 = paliers de l'instance (48 h brut, 1 an la minute, 3 ans
	// les 5 minutes, heures et jours sans limite).
	KeepDays int `json:"keep_days,omitempty"`
	// Seuils propres a cette cible. 0 = valeur de l'instance. Une liaison
	// connue pour etre mauvaise ne doit pas crier tous les jours, et une
	// liaison qui compte merite d'etre surveillee de plus pres.
	LossWarn  float64 `json:"loss_warn,omitempty"`
	LossCrit  float64 `json:"loss_crit,omitempty"`
	LatFactor float64 `json:"lat_factor,omitempty"`
	// CertOff : ne pas surveiller le certificat de cette cible TCP. Utile
	// pour un port qui ne parle pas TLS, ou dont le certificat appartient
	// a quelqu'un d'autre.
	CertOff bool `json:"cert_off,omitempty"`
	// DCCheck is the id of the peer double-check this target exists for.
	// Empty for every ordinary target.
	DCCheck string `json:"dc_check,omitempty"`
	// PrimaryProbeID is the probe that decides this target's status and runs
	// its traceroutes. Zero is the instance's own local probe, which is what
	// every target has until someone chooses otherwise. It is set through its
	// own route rather than with the rest of these, because it is a statement
	// about probes and is validated against what each probe may measure.
	PrimaryProbeID int64 `json:"primary_probe_id"`
	// DNSName and DNSType are the query a dns target times (see dns.go).
	// Empty on every other protocol.
	DNSName string `json:"dns_name,omitempty"`
	DNSType string `json:"dns_type,omitempty"`
	// HTTPPath : le chemin demande par une cible "http". Vide valant "/".
	HTTPPath string `json:"http_path,omitempty"`
	// HTTPScheme : "http" ou "https" quand l'exploitant le dit. Vide, le
	// port decide, comme pour le detail de temps de reponse.
	HTTPScheme string `json:"http_scheme,omitempty"`
}

type Category struct {
	ID       int64     `json:"id"`
	ParentID *int64    `json:"parent_id"`
	Slug     string    `json:"slug"`
	MenuFR   string    `json:"menu_fr"`
	MenuEN   string    `json:"menu_en"`
	Public   bool      `json:"public"`
	Targets  []*Target `json:"targets"`
	// Params : valeurs appliquees aux cibles de la categorie qui n'en
	// declarent pas. Liaison dynamique : les changer ici change ce que
	// mesurent toutes celles qui heritent, sans les toucher une par une.
	Params TargetParams `json:"params"`
}

// TargetParams est l'ensemble des reglages qu'une cible peut heriter de sa
// categorie, puis de l'instance. Zero signifie « pas de valeur a ce
// niveau », a tous les niveaux, ce qui rend la cascade lisible : la
// premiere valeur non nulle en descendant gagne.
type TargetParams struct {
	IntervalS  int64   `json:"interval_s,omitempty"`
	Packets    int     `json:"packets,omitempty"`
	SpacingMs  int     `json:"spacing_ms,omitempty"`
	TimeoutMs  int     `json:"timeout_ms,omitempty"`
	KeepDays   int     `json:"keep_days,omitempty"`
	TraceHours int     `json:"trace_hours,omitempty"`
	LossWarn   float64 `json:"loss_warn,omitempty"`
	LossCrit   float64 `json:"loss_crit,omitempty"`
	LatFactor  float64 `json:"lat_factor,omitempty"`
}

const catParamCols = `interval_s,packets,spacing_ms,timeout_ms,keep_days,
                      trace_hours,loss_warn,loss_crit,lat_factor`

func scanParams(scan func(...any) error) (TargetParams, error) {
	var p TargetParams
	err := scan(&p.IntervalS, &p.Packets, &p.SpacingMs, &p.TimeoutMs,
		&p.KeepDays, &p.TraceHours, &p.LossWarn, &p.LossCrit, &p.LatFactor)
	return p, err
}

// CategoryParams reads the parameters of every category, once, so that
// resolving a list of targets costs one query rather than one per target.
func (s *Store) CategoryParams() map[int64]TargetParams {
	out := map[int64]TargetParams{}
	rows, err := s.cfg.Query(`SELECT id,` + catParamCols + ` FROM categories`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		p, err := scanParams(func(dst ...any) error {
			return rows.Scan(append([]any{&id}, dst...)...)
		})
		if err == nil {
			out[id] = p
		}
	}
	return out
}

// categoryInputError identifies a rejected edit, not a database failure.
type categoryInputError struct{ error }

// SetCategoryParams stores what the category lends to its targets. The
// values are checked against the same limits as a target's own, so a
// category cannot push a target into a state the target itself would have
// been refused.
func (s *Store) SetCategoryParams(id int64, p TargetParams) error {
	if err := checkParams(p); err != nil {
		return categoryInputError{err}
	}
	_, err := s.applyCategoryChange(id,
		`UPDATE categories SET interval_s=?,packets=?,spacing_ms=?,timeout_ms=?,
		        keep_days=?,trace_hours=?,loss_warn=?,loss_crit=?,lat_factor=?
		  WHERE id=?`,
		p.IntervalS, p.Packets, p.SpacingMs, p.TimeoutMs, p.KeepDays,
		p.TraceHours, p.LossWarn, p.LossCrit, p.LatFactor, id)
	return err
}

// targetCols is the column list every target query shares, so adding a
// column is one edit rather than five.
const targetCols = `id,category_id,slug,title,host,proto,interval_s,packets,
	        spacing_ms,timeout_ms,public,enabled,family,port,pin_ip,alerts_off,archived_at,trace_hours,hide_host,keep_days,loss_warn,loss_crit,lat_factor,cert_off,dc_check,primary_probe_id,dns_name,dns_type,http_path,http_scheme`

// inheritableFields maps the name the interface uses to the column it
// clears. Only these can be inherited; the host, the protocol, the port and
// the family are what makes a target a target rather than a copy of its
// neighbours, and they are never lent by a category.
var inheritableFields = map[string]string{
	"interval_s": "interval_s", "packets": "packets", "spacing_ms": "spacing_ms",
	"timeout_ms": "timeout_ms", "keep_days": "keep_days",
	"trace_hours": "trace_hours", "loss_warn": "loss_warn",
	"loss_crit": "loss_crit", "lat_factor": "lat_factor",
}

// InheritCounts says, per field, how many live targets of a category take
// their value from it. An edit that reaches twenty targets should say so
// before it is saved, not after somebody notices the graphs changed shape.
func (s *Store) InheritCounts(catID int64) map[string]int {
	out := map[string]int{}
	for name, col := range inheritableFields {
		var n int
		s.cfg.QueryRow(`SELECT COUNT(*) FROM targets
		                 WHERE category_id=? AND archived_at=0 AND `+col+`=0`,
			catID).Scan(&n)
		out[name] = n
	}
	return out
}

// ResetToInherit clears the named fields on every live target of a category,
// so the category's value applies to them. Every target of an instance
// upgrading to this version carries explicit values, so without this a
// category parameter would change nothing and look broken.
func (s *Store) ResetToInherit(catID int64, fields []string) (int64, error) {
	if len(fields) == 0 {
		return 0, categoryInputError{fmt.Errorf("name at least one parameter to reset")}
	}
	set := make([]string, 0, len(fields))
	for _, f := range fields {
		col, ok := inheritableFields[f]
		if !ok {
			return 0, categoryInputError{fmt.Errorf("%q is not a parameter a category can lend", f)}
		}
		set = append(set, col+"=0")
	}
	return s.applyCategoryChange(catID, `UPDATE targets SET `+strings.Join(set, ",")+
		` WHERE category_id=? AND archived_at=0`, catID)
}

// Both changing a category and resetting target overrides can invalidate a
// burst. Read the proposed values through the same transaction so a rejected
// change is never visible to the probe, even briefly.
func (s *Store) applyCategoryChange(catID int64, query string, args ...any) (int64, error) {
	tx, err := s.cfg.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	params, err := scanParams(tx.QueryRow(`SELECT `+catParamCols+` FROM categories WHERE id=?`, catID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, categoryInputError{errors.New("unknown category")}
	}
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(`SELECT `+targetCols+
		` FROM targets WHERE category_id=? AND archived_at=0`, catID)
	if err != nil {
		return 0, err
	}
	ts, err := scanTargets(rows)
	rows.Close()
	if err != nil {
		return 0, err
	}
	shipped := shippedParams()
	for _, t := range ts {
		t.inherit(params)
		t.inherit(shipped)
		if err := checkTarget(t); err != nil {
			return 0, categoryInputError{fmt.Errorf("these values do not work for %s (%s): %w", t.Title, t.Slug, err)}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.notifyTargets()
	return n, nil
}

// inherit fills the zero fields of a target from its category. It is the
// whole of the dynamic binding: nothing is copied into the target, so a
// change to the category is seen by every target that did not state its own
// value, at the next read.
func (t *Target) inherit(p TargetParams) {
	if t.IntervalS == 0 {
		t.IntervalS = p.IntervalS
	}
	if t.Packets == 0 {
		t.Packets = p.Packets
	}
	if t.SpacingMs == 0 {
		t.SpacingMs = p.SpacingMs
	}
	if t.TimeoutMs == 0 {
		t.TimeoutMs = p.TimeoutMs
	}
	if t.KeepDays == 0 {
		t.KeepDays = p.KeepDays
	}
	if t.TraceHours == 0 {
		t.TraceHours = p.TraceHours
	}
	if t.LossWarn == 0 {
		t.LossWarn = p.LossWarn
	}
	if t.LossCrit == 0 {
		t.LossCrit = p.LossCrit
	}
	if t.LatFactor == 0 {
		t.LatFactor = p.LatFactor
	}
}

// shippedParams are the last resort, below the category and the instance:
// what a target measures when nobody said anything anywhere.
func shippedParams() TargetParams {
	return TargetParams{IntervalS: 60, Packets: 20, SpacingMs: 500, TimeoutMs: 2000}
}

// resolve fills a list of targets from their category, then from what the
// binary ships. Callers that mean to edit a target read the raw row
// instead: the difference between "inherits 60 s" and "states 60 s" is the
// whole point, and an edit form that resolved would quietly turn the first
// into the second.
func (s *Store) resolve(ts []*Target) []*Target {
	params := s.CategoryParams()
	shipped := shippedParams()
	for _, t := range ts {
		t.inherit(params[t.CategoryID])
		t.inherit(shipped)
	}
	return ts
}

func (s *Store) ProbeID(slug, name, location string, local bool) (int64, error) {
	l := 0
	if local {
		l = 1
	}
	_, err := s.cfg.Exec(
		`INSERT INTO probes(slug,name,location,local,enabled) VALUES(?,?,?,?,1)
		 ON CONFLICT(slug) DO UPDATE SET name=excluded.name, location=excluded.location`,
		slug, name, location, l)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.cfg.QueryRow(`SELECT id FROM probes WHERE slug=?`, slug).Scan(&id)
	return id, err
}

func (s *Store) TouchProbe(id int64) {
	s.cfg.Exec(`UPDATE probes SET last_seen_at=? WHERE id=?`, time.Now().Unix(), id)
}

func (s *Store) ActiveTargets() ([]*Target, error) {
	rows, err := s.cfg.Query(
		`SELECT ` + targetCols + `
		   FROM targets WHERE enabled=1 AND archived_at=0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ts, err := scanTargets(rows)
	if err != nil {
		return nil, err
	}
	// The probe needs effective values: a target inheriting its interval
	// must be measured at the category's, not at zero.
	return s.resolve(ts), nil
}

func scanTargets(rows *sql.Rows) ([]*Target, error) {
	var out []*Target
	for rows.Next() {
		t := &Target{}
		var pub, en, off, hide, certOff int
		if err := rows.Scan(&t.ID, &t.CategoryID, &t.Slug, &t.Title, &t.Host,
			&t.Proto, &t.IntervalS, &t.Packets, &t.SpacingMs, &t.TimeoutMs,
			&pub, &en, &t.Family, &t.Port, &t.PinIP, &off, &t.ArchivedAt, &t.TraceHours, &hide, &t.KeepDays,
			&t.LossWarn, &t.LossCrit, &t.LatFactor, &certOff, &t.DCCheck, &t.PrimaryProbeID,
			&t.DNSName, &t.DNSType, &t.HTTPPath, &t.HTTPScheme); err != nil {
			return nil, err
		}
		t.Public, t.Enabled, t.AlertsOff = pub == 1, en == 1, off == 1
		t.HideHost, t.CertOff = hide == 1, certOff == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) Tree(publicOnly bool) ([]*Category, error) {
	rows, err := s.cfg.Query(
		`SELECT id,parent_id,slug,menu_fr,menu_en,public,` + catParamCols +
			` FROM categories ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cats []*Category
	byID := map[int64]*Category{}
	for rows.Next() {
		c := &Category{Targets: []*Target{}}
		var pub int
		var parent sql.NullInt64
		if err := rows.Scan(&c.ID, &parent, &c.Slug, &c.MenuFR, &c.MenuEN, &pub,
			&c.Params.IntervalS, &c.Params.Packets, &c.Params.SpacingMs,
			&c.Params.TimeoutMs, &c.Params.KeepDays, &c.Params.TraceHours,
			&c.Params.LossWarn, &c.Params.LossCrit, &c.Params.LatFactor); err != nil {
			return nil, err
		}
		if parent.Valid {
			v := parent.Int64
			c.ParentID = &v
		}
		c.Public = pub == 1
		if publicOnly && !c.Public {
			continue
		}
		cats = append(cats, c)
		byID[c.ID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	trows, err := s.cfg.Query(
		`SELECT ` + targetCols + `
		   FROM targets WHERE archived_at=0 AND dc_check='' ORDER BY title`)
	if err != nil {
		return nil, err
	}
	defer trows.Close()
	targets, err := scanTargets(trows)
	if err != nil {
		return nil, err
	}
	// Effective values: the tree feeds the overview and the public pages,
	// which show what a target measures, not what its row happens to hold.
	targets = s.resolve(targets)
	for _, t := range targets {
		if publicOnly && !t.Public {
			continue
		}
		if publicOnly && t.HideHost {
			copy := *t
			copy.Host, copy.Port, copy.PinIP, copy.DNSName = "", 0, "", ""
			t = &copy
		}
		if c, ok := byID[t.CategoryID]; ok {
			c.Targets = append(c.Targets, t)
		}
	}
	return cats, nil
}

func (s *Store) TargetByID(id int64) (*Target, error) {
	rows, err := s.cfg.Query(
		`SELECT `+targetCols+`
		   FROM targets WHERE id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ts, err := scanTargets(rows)
	if err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		return nil, sql.ErrNoRows
	}
	return ts[0], nil
}

// lookupIPv6 is the resolver used to decide whether a name has an IPv6
// destination. A variable so tests do not depend on the DNS of the machine
// they run on.
var lookupIPv6 = func(host string) ([]net.IP, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupIP(ctx, "ip6", host)
}

func hasAAAA(host string) (bool, error) {
	ips, err := lookupIPv6(host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && (dnsErr.IsNotFound || dnsErr.Err == "no such host") {
			return false, nil // the name resolves, just not in IPv6
		}
		return false, err
	}
	return len(ips) > 0, nil
}

// familyOfAddresses says which address family the measurements of a target
// actually used, from the addresses that answered, and whether they mixed
// the two. Mixing is the defect worth naming: a target that does not state
// a family can change family under its own history, so its graph holds two
// different paths with no way to tell them apart afterwards.
func familyOfAddresses(addrs []string) (family int, mixed bool) {
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			continue
		}
		f := 6
		if ip.To4() != nil {
			f = 4
		}
		if family == 0 {
			family = f
			continue
		}
		if family != f {
			return 0, true
		}
	}
	return family, false
}

// otherFamily is the address family a twin measures: 4 becomes 6 and 6
// becomes 4. A target left on automatic has no twin, since it does not
// state which family it measures.
func otherFamily(f int) int {
	switch f {
	case 4:
		return 6
	case 6:
		return 4
	}
	return 0
}

// FindTwin returns the target measuring the same service in the other
// address family. Twins are recognised by what they measure — same host,
// same protocol, same port, the other family — rather than by a stored
// link: a pair built by hand years ago is a pair all the same, and renaming
// either one does not break it.
func (s *Store) FindTwin(t *Target) (*Target, error) {
	want := otherFamily(t.Family)
	if want == 0 {
		return nil, sql.ErrNoRows
	}
	var id int64
	err := s.cfg.QueryRow(
		`SELECT id FROM targets
		  WHERE archived_at=0 AND id<>? AND family=? AND proto=? AND port=?
		    AND lower(host)=lower(?) ORDER BY id LIMIT 1`,
		t.ID, want, t.Proto, t.Port, t.Host).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.TargetByID(id)
}

// CreateTwin measures the same service in the other address family, as a
// target of its own. The two families cross different networks, with
// different latency and different failures: one series holding both would
// average away exactly what the pair exists to show.
//
// A target left on automatic is pinned to IPv4 in the process, because a
// pair only means something when each side states what it measures.
func (s *Store) CreateTwin(id int64) (*Target, error) {
	t, err := s.TargetByID(id)
	if err != nil {
		return nil, err
	}
	if t.ArchivedAt != 0 {
		return nil, fmt.Errorf("this target is archived")
	}
	if ip := net.ParseIP(t.Host); ip != nil {
		return nil, fmt.Errorf("%s is a literal address: it exists in one family only, "+
			"so add the other address as its own target", t.Host)
	}
	if t.Family == 0 {
		// Automatic never stated a family, so nothing deliberate is being
		// overridden here — and the bare name is worth giving to the family
		// that is not the legacy one. The target keeps IPv6 and the twin
		// takes the -v4 suffix, provided the name actually has an AAAA.
		// Without one there is no pair to build, and saying so beats
		// creating a target that can only fail.
		v6, err := hasAAAA(t.Host)
		if err != nil {
			return nil, fmt.Errorf("resolving %s: %w", t.Host, err)
		}
		if !v6 {
			return nil, fmt.Errorf("%s has no AAAA record: there is no IPv6 "+
				"destination to pair with", t.Host)
		}
		t.Family = 6
		if err := s.UpdateTarget(t); err != nil {
			return nil, err
		}
	}
	if twin, err := s.FindTwin(t); err == nil {
		return twin, fmt.Errorf("%s already measures this over IPv%d", twin.Slug, twin.Family)
	}
	want := otherFamily(t.Family)
	twin := *t
	twin.ID, twin.Family, twin.ArchivedAt = 0, want, 0
	twin.Slug = fmt.Sprintf("%s-v%d", strings.TrimSuffix(
		strings.TrimSuffix(t.Slug, "-v4"), "-v6"), want)
	twin.Title = fmt.Sprintf("%s (IPv%d)", strings.TrimSuffix(
		strings.TrimSuffix(t.Title, " (IPv4)"), " (IPv6)"), want)
	newID, err := s.CreateTarget(&twin)
	if err != nil {
		return nil, err
	}
	return s.TargetByID(newID)
}

// slugify turns a title into the address its public page will have. Accents
// are folded rather than dropped, so "Réseau Café" gives "reseau-cafe" and
// not "rseau-caf"; anything else becomes a separator, and runs of separators
// collapse.
func slugify(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if f, ok := foldAccent[r]; ok {
			r = f
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 80 {
		out = strings.Trim(out[:80], "-")
	}
	return out
}

var foldAccent = map[rune]rune{
	'à': 'a', 'á': 'a', 'â': 'a', 'ä': 'a', 'ã': 'a', 'å': 'a',
	'ç': 'c', 'è': 'e', 'é': 'e', 'ê': 'e', 'ë': 'e',
	'ì': 'i', 'í': 'i', 'î': 'i', 'ï': 'i', 'ñ': 'n',
	'ò': 'o', 'ó': 'o', 'ô': 'o', 'ö': 'o', 'õ': 'o', 'ø': 'o',
	'ù': 'u', 'ú': 'u', 'û': 'u', 'ü': 'u', 'ý': 'y', 'ÿ': 'y',
}

// freeSlug returns a slug not already taken in that category, adding -2, -3
// and so on. Creating a target must not fail on a name collision: the
// operator asked for a target, not for a lesson in identifiers.
func (s *Store) freeSlug(categoryID int64, want string, exceptID int64) string {
	if want == "" {
		want = "target"
	}
	for i := 1; i < 500; i++ {
		try := want
		if i > 1 {
			try = fmt.Sprintf("%s-%d", want, i)
		}
		var id int64
		err := s.cfg.QueryRow(
			`SELECT id FROM targets WHERE category_id=? AND slug=?`,
			categoryID, try).Scan(&id)
		if err != nil || id == exceptID {
			return try
		}
	}
	return fmt.Sprintf("%s-%d", want, time.Now().Unix())
}

// SlugTaken says which target already answers at that address, if any, so a
// refusal can name it instead of quoting a database constraint.
func (s *Store) SlugTaken(categoryID int64, slug string, exceptID int64) (string, bool) {
	var id int64
	var title string
	err := s.cfg.QueryRow(
		`SELECT id,title FROM targets WHERE category_id=? AND slug=?`,
		categoryID, slug).Scan(&id, &title)
	if err != nil || id == exceptID {
		return "", false
	}
	return title, true
}

// TargetBySlug finds a target by the slug its public page uses.
func (s *Store) TargetBySlug(slug string) (*Target, error) {
	var id int64
	if err := s.cfg.QueryRow(`SELECT id FROM targets WHERE slug=?`, slug).Scan(&id); err != nil {
		return nil, err
	}
	return s.TargetByID(id)
}

// MoveCategory changes the order the categories appear in, by swapping this
// one with its neighbour. Positions are rewritten from scratch each time, so
// they stay contiguous whatever was there before.
func (s *Store) MoveCategory(id int64, up bool) error {
	cats, err := s.Tree(false)
	if err != nil {
		return err
	}
	at := -1
	for i, c := range cats {
		if c.ID == id {
			at = i
		}
	}
	if at < 0 {
		return fmt.Errorf("category not found")
	}
	other := at + 1
	if up {
		other = at - 1
	}
	if other < 0 || other >= len(cats) {
		return nil // already at the end: nothing to do, and not an error
	}
	cats[at], cats[other] = cats[other], cats[at]
	for i, c := range cats {
		if _, err := s.cfg.Exec(`UPDATE categories SET position=? WHERE id=?`, i+1, c.ID); err != nil {
			return err
		}
	}
	s.notifyTargets()
	return nil
}

// UpdateCategory renames a category or changes its visibility. Only the
// fields given are changed.
func (s *Store) UpdateCategory(id int64, fr, en *string, public *bool) error {
	if fr != nil {
		if strings.TrimSpace(*fr) == "" {
			return fmt.Errorf("the French label cannot be empty")
		}
		if _, err := s.cfg.Exec(`UPDATE categories SET menu_fr=? WHERE id=?`, *fr, id); err != nil {
			return err
		}
	}
	if en != nil {
		if strings.TrimSpace(*en) == "" {
			return fmt.Errorf("the English label cannot be empty")
		}
		if _, err := s.cfg.Exec(`UPDATE categories SET menu_en=? WHERE id=?`, *en, id); err != nil {
			return err
		}
	}
	if public != nil {
		if _, err := s.cfg.Exec(`UPDATE categories SET public=? WHERE id=?`, b2i(*public), id); err != nil {
			return err
		}
	}
	s.notifyTargets()
	return nil
}

// DeleteCategory refuses to remove a category that still holds targets,
// rather than silently orphaning their measurements.
// archiveCategoryID returns the category that holds archived targets,
// creating it on first use. It exists because targets.category_id carries
// ON DELETE CASCADE: an archived target left in a category being deleted
// would be deleted with it, taking its history along. Parking it here keeps
// the foreign key satisfied and the measurements intact.
func (s *Store) archiveCategoryID() (int64, error) {
	var id int64
	err := s.cfg.QueryRow(`SELECT id FROM categories WHERE slug='archive'`).Scan(&id)
	if err == nil {
		return id, nil
	}
	return s.CreateCategory("archive", "Archive", "Archive", false)
}

func (s *Store) DeleteCategory(id int64) error {
	// Archived targets are not counted. Deleting a target archives it so its
	// history survives, and those rows kept the category: a category the
	// operator had emptied could then never be deleted, and the message told
	// him to move targets he could no longer see.
	var n int
	if err := s.cfg.QueryRow(
		`SELECT COUNT(*) FROM targets WHERE category_id=? AND archived_at=0`, id).
		Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("this category still holds %d target(s): move or delete them first", n)
	}
	var archived int
	s.cfg.QueryRow(`SELECT COUNT(*) FROM targets WHERE category_id=? AND archived_at>0`,
		id).Scan(&archived)
	if archived > 0 {
		arch, err := s.archiveCategoryID()
		if err != nil {
			return fmt.Errorf("archive category: %w", err)
		}
		if arch == id {
			// The archive itself. Deleting it would destroy the history it
			// exists to hold, so it goes only once it is empty.
			return fmt.Errorf("this category holds %d archived target(s) and their "+
				"measurements: purge them from the archived targets list first", archived)
		}
		if _, err := s.cfg.Exec(
			`UPDATE targets SET category_id=? WHERE category_id=? AND archived_at>0`,
			arch, id); err != nil {
			return fmt.Errorf("moving %d archived target(s) out of the way: %w",
				archived, err)
		}
	}
	res, err := s.cfg.Exec(`DELETE FROM categories WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("category not found")
	}
	s.notifyTargets()
	return nil
}

func (s *Store) CreateCategory(slug, fr, en string, public bool) (int64, error) {
	p := 0
	if public {
		p = 1
	}
	res, err := s.cfg.Exec(
		`INSERT INTO categories(slug,menu_fr,menu_en,public) VALUES(?,?,?,?)`,
		slug, fr, en, p)
	if err != nil {
		return 0, err
	}
	s.notifyTargets()
	return res.LastInsertId()
}

// migrateTCPPorts moves the port of older TCP targets ("host:443") into
// its own column, so that host and port can be edited separately.
// migratePathEventScope attaches the route events recorded before they were
// scoped to the target they describe. They were written global, with the
// target's name in front of the title, which is why every target's page used
// to show every other target's route changes. The name is what identifies
// them now; one that no longer matches a target is scoped to nothing rather
// than kept on display everywhere, because an event whose path we cannot
// name is not an event anybody can act on.
func migratePathEventScope(db *sql.DB) {
	var pending int
	db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='path' AND scope='global'`).
		Scan(&pending)
	if pending == 0 {
		return
	}
	res, err := db.Exec(
		`UPDATE events SET scope='target', title='Route changed',
		        scope_id=(SELECT t.id FROM targets t
		                   WHERE events.title = t.title || ': route changed')
		  WHERE kind='path' AND scope='global'`)
	if err != nil {
		log.Printf("migration of route events: %v", err)
		return
	}
	n, _ := res.RowsAffected()
	var orphans int
	db.QueryRow(`SELECT COUNT(*) FROM events
	              WHERE kind='path' AND scope='target' AND scope_id IS NULL`).Scan(&orphans)
	log.Printf("route events attached to their target: %d (%d without a match)",
		n-int64(orphans), orphans)
}

func migrateTCPPorts(db *sql.DB) {
	rows, err := db.Query(`SELECT id,host FROM targets WHERE proto='tcp' AND port=0`)
	if err != nil {
		return
	}
	type fix struct {
		id         int64
		host, port string
	}
	var list []fix
	for rows.Next() {
		var f fix
		var h string
		if rows.Scan(&f.id, &h) == nil {
			if host, port, err := net.SplitHostPort(h); err == nil {
				f.host, f.port = host, port
				list = append(list, f)
			}
		}
	}
	rows.Close()
	for _, f := range list {
		n, err := strconv.Atoi(f.port)
		if err != nil || n < 1 || n > 65535 {
			continue
		}
		db.Exec(`UPDATE targets SET host=?, port=? WHERE id=?`, f.host, n, f.id)
	}
}

// normalizeHost cleans what people paste: a leading tab or spaces, a
// non-breaking or zero-width space, a URL around the name, brackets around
// an IPv6 address, a trailing dot. What remains must be an IP address or a
// host name, otherwise the target is refused with a clear message rather
// than measured forever against something impossible.
// preCleanHost removes what a copy-paste brings along, before the host is
// split from its port: doing it the other way round made "https://x/y" come
// out as the host "https", split on the first colon.
func preCleanHost(raw string) (string, error) {
	h := strings.Map(func(r rune) rune {
		switch r {
		case '\u00a0', '\u200b', '\u200c', '\u200d', '\ufeff', 0:
			return -1
		}
		return r
	}, raw)
	// Whitespace is only stripped at both ends. Removing it inside would
	// silently glue two values together: "1.1.1.1 8.8.8.8" would become a
	// plausible host name and be measured forever.
	h = strings.TrimSpace(h)
	if strings.ContainsFunc(h, unicode.IsSpace) {
		return "", fmt.Errorf("the host contains a space: paste a single address or name")
	}
	if i := strings.Index(h, "://"); i >= 0 { // a pasted URL
		h = h[i+3:]
	}
	if i := strings.IndexAny(h, "/?#"); i >= 0 {
		h = h[:i]
	}
	if i := strings.LastIndex(h, "@"); i >= 0 { // user:pass@host
		h = h[i+1:]
	}
	return h, nil
}

func normalizeHost(raw string) (string, error) {
	h, err := preCleanHost(raw)
	if err != nil {
		return "", err
	}
	h = strings.Trim(h, "[]")
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return "", fmt.Errorf("the host is empty")
	}
	if len(h) > 253 {
		return "", fmt.Errorf("the host is too long")
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.String(), nil // canonical form
	}
	lower := strings.ToLower(h)
	for _, label := range strings.Split(lower, ".") {
		if label == "" || len(label) > 63 {
			return "", fmt.Errorf("%q is neither an IP address nor a host name", strings.TrimSpace(raw))
		}
		for i, r := range label {
			ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
				(r == '-' && i > 0 && i < len(label)-1) || r == '_'
			if !ok {
				return "", fmt.Errorf("%q is neither an IP address nor a host name", strings.TrimSpace(raw))
			}
		}
	}
	return lower, nil
}

// checkTarget validates the settings shared by creation and update. The
// burst must fit in the interval, with a margin.
// The protocols a target may be measured with. One list, so that adding one
// is a single edit and so that nothing can be stored that Prober.Run would
// not recognise.
var knownProtos = []string{"icmp", "tcp", "udp", "dns", "ntp", "http", "ssh"}

func validProto(p string) bool {
	for _, k := range knownProtos {
		if p == k {
			return true
		}
	}
	return false
}

// ICMP and DNS send a burst while earlier packets are still in flight.
// The other protocols wait for each answer before sending the next request.
// Their spacing is a minimum between starts, so a timeout can consume it.
func (t *Target) burstMillis() int64 {
	n, gap, timeout := int64(t.Packets), int64(t.SpacingMs), int64(t.TimeoutMs)
	switch t.Proto {
	case "", "icmp", "dns":
		return n*gap + timeout
	default:
		return max(n-1, 0)*max(gap, timeout) + timeout
	}
}

func checkTarget(t *Target) error {
	// The host is cleaned before anything else: a tab pasted in front of an
	// address must not create a target that can never be measured.
	pre, err := preCleanHost(t.Host)
	if err != nil {
		return err
	}
	host, port := pre, ""
	if h, p, e := net.SplitHostPort(pre); e == nil && net.ParseIP(pre) == nil {
		host, port = h, p
	}
	clean, err2 := normalizeHost(host)
	if err2 != nil {
		return err2
	}
	t.Host = clean
	if port != "" && t.Port == 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(port)); err == nil {
			t.Port = n
		}
	}
	t.Title = strings.TrimSpace(t.Title)
	t.PinIP = strings.TrimSpace(t.PinIP)
	if t.PinIP != "" {
		ip := net.ParseIP(t.PinIP)
		if ip == nil {
			return fmt.Errorf("the pinned address %q is not an IP address", t.PinIP)
		}
		t.PinIP = ip.String()
	}
	if t.Family != 0 && t.Family != 4 && t.Family != 6 {
		return fmt.Errorf("family must be 0 (auto), 4 or 6")
	}
	// The protocol was never checked anywhere: not here, not in the API, and
	// Prober.Run is a switch whose default is ICMP. A target could therefore
	// say "udp", or "quux", be stored as it was written, be shown as that in
	// the back-office and named as that in its alerts — and be measured with
	// ICMP throughout. Every surface agreed on the same wrong answer, which
	// is the worst shape a defect of this kind can take, because nothing
	// looks out of place. Found while designing the UDP echo probe, in
	// discussion #69.
	//
	// Empty means ICMP rather than being refused. It is what the prober has
	// always done with it, so reading it that way changes no measurement; it
	// only writes down what was already true.
	t.Proto = strings.ToLower(strings.TrimSpace(t.Proto))
	if t.Proto == "" {
		t.Proto = "icmp"
	}
	if !validProto(t.Proto) {
		return fmt.Errorf("protocol must be one of %s", strings.Join(knownProtos, ", "))
	}
	if t.Proto == "http" {
		if _, err := httpURL(t); err != nil {
			return err
		}
	}
	if t.Proto == "tcp" {
		if t.Port == 0 {
			if _, p, err := net.SplitHostPort(t.Host); err == nil {
				if n, err := strconv.Atoi(p); err == nil {
					t.Port = n
				}
			}
		}
		if t.Port < 1 || t.Port > 65535 {
			return fmt.Errorf("a TCP target needs a port between 1 and 65535")
		}
	}
	// An echo target defaults to 7, the RFC 862 port, which is what a Junos
	// probe-server listens on. It stays settable because a receiver can be
	// told to use the 49160-65535 range instead.
	if t.Proto == "udp" {
		if t.Port == 0 {
			t.Port = udpEchoPort
		}
		if t.Port < 1 || t.Port > 65535 {
			return fmt.Errorf("a UDP echo target needs a port between 1 and 65535 (7 by default)")
		}
	}
	if err := checkDNSQuery(t); err != nil {
		return err
	}
	// Zero means "inherit from the category, then from what the binary
	// ships". The caller validates the effective values separately, so a
	// target cannot end up measuring something the limits would refuse.
	if t.Packets != 0 && (t.Packets < 3 || t.Packets > 50) {
		return fmt.Errorf("packets must be 0 (inherit) or between 3 and 50")
	}
	// Any interval from 10 seconds to a day: what actually matters is that
	// the burst fits in it, which the next check enforces.
	if t.IntervalS != 0 && (t.IntervalS < 10 || t.IntervalS > 86400) {
		return fmt.Errorf("interval_s must be 0 (inherit) or between 10 seconds " +
			"and 86400 (one day)")
	}
	if t.SpacingMs < 0 || t.TimeoutMs < 0 {
		return fmt.Errorf("spacing_ms and timeout_ms must not be negative")
	}
	// Checked here rather than only in the API, so creation and update
	// share the same limits whatever the caller.
	if t.KeepDays < 0 || t.KeepDays > 3650 {
		return fmt.Errorf("keep_days must be between 0 (instance tiers) and 3650")
	}
	if t.TraceHours < 0 || t.TraceHours > 720 {
		return fmt.Errorf("trace_hours must be between 0 (instance default) and 720")
	}
	// Seuils : 0 signifie « valeur de l'instance ». Au-dela, un seuil de
	// perte est un pourcentage, et un seuil critique sous le seuil
	// d'avertissement rendrait l'etat incoherent.
	for _, v := range []struct {
		name string
		val  float64
	}{{"loss_warn", t.LossWarn}, {"loss_crit", t.LossCrit}} {
		if v.val < 0 || v.val > 100 {
			return fmt.Errorf("%s must be a percentage between 0 (instance default) and 100",
				v.name)
		}
	}
	if t.LossWarn > 0 && t.LossCrit > 0 && t.LossCrit < t.LossWarn {
		return fmt.Errorf("loss_crit must not be below loss_warn")
	}
	if t.LatFactor != 0 && (t.LatFactor < 1.05 || t.LatFactor > 100) {
		return fmt.Errorf("lat_factor must be 0 (instance default) or between 1.05 and 100")
	}
	// Bound inputs before converting to durations or multiplying by the
	// packet count. No individual delay can fit beyond a day's interval.
	if t.SpacingMs > 86400000 || t.TimeoutMs > 86400000 {
		return fmt.Errorf("spacing_ms and timeout_ms must not exceed one day")
	}
	if t.IntervalS > 0 && t.Packets > 0 && t.burstMillis() > t.IntervalS*750 {
		return fmt.Errorf("%s burst can take %d ms, exceeding 75%% of the interval (%d ms): "+
			"increase interval_s or reduce packets, spacing_ms or timeout_ms", t.Proto, t.burstMillis(), t.IntervalS*750)
	}
	return nil
}

// checkParams validates what a category lends to its targets, against the
// same limits a target's own values face. A category must not be able to
// push a target into a state the target itself would have been refused.
func checkParams(p TargetParams) error {
	t := &Target{Proto: "icmp", Host: "192.0.2.1", Title: "check",
		IntervalS: p.IntervalS, Packets: p.Packets, SpacingMs: p.SpacingMs,
		TimeoutMs: p.TimeoutMs, KeepDays: p.KeepDays, TraceHours: p.TraceHours,
		LossWarn: p.LossWarn, LossCrit: p.LossCrit, LatFactor: p.LatFactor}
	return checkTarget(t)
}

// checkEffective validates a target as it will actually be measured, once
// its category and the shipped values have filled its gaps. A category set
// to a 10-second interval cannot make a 20-packet target overrun its burst
// without somebody being told.
func (s *Store) checkEffective(t *Target) error {
	eff := *t
	eff.inherit(s.CategoryParams()[t.CategoryID])
	eff.inherit(shippedParams())
	if err := checkTarget(&eff); err != nil {
		return fmt.Errorf("with the values inherited from its category: %w", err)
	}
	return nil
}

// UpdateTarget saves an existing target, including its visibility.
func (s *Store) UpdateTarget(t *Target) error {
	if err := checkTarget(t); err != nil {
		return err
	}
	if err := s.checkEffective(t); err != nil {
		return err
	}
	_, err := s.cfg.Exec(
		`UPDATE targets SET category_id=?,slug=?,title=?,host=?,proto=?,family=?,interval_s=?,packets=?,
		        spacing_ms=?,timeout_ms=?,public=?,enabled=?,port=?,pin_ip=?,alerts_off=?,trace_hours=?,hide_host=?,keep_days=?,
		        loss_warn=?,loss_crit=?,lat_factor=?,cert_off=?,dc_check=?,dns_name=?,dns_type=?,http_path=?,http_scheme=? WHERE id=?`,
		t.CategoryID, t.Slug, t.Title, t.Host, t.Proto, t.Family, t.IntervalS, t.Packets,
		t.SpacingMs, t.TimeoutMs, b2i(t.Public), b2i(t.Enabled), t.Port, t.PinIP, b2i(t.AlertsOff), t.TraceHours, b2i(t.HideHost), t.KeepDays,
		t.LossWarn, t.LossCrit, t.LatFactor, b2i(t.CertOff), t.DCCheck, t.DNSName, t.DNSType, t.HTTPPath, t.HTTPScheme, t.ID)
	if err != nil {
		return slugError(err, t.Slug)
	}
	s.notifyTargets()
	return nil
}

// slugError turns the database's constraint message into one an operator can
// act on. "UNIQUE constraint failed: targets.category_id, targets.slug" says
// nothing about what to do; naming the address does.
func slugError(err error, slug string) error {
	if err != nil && strings.Contains(err.Error(), "targets.slug") {
		return fmt.Errorf("/t/%s is already the address of another target in this "+
			"category: give this one another address", slug)
	}
	return err
}

func (s *Store) CreateTarget(t *Target) (int64, error) {
	if err := checkTarget(t); err != nil {
		return 0, err
	}
	if err := s.checkEffective(t); err != nil {
		return 0, err
	}
	res, err := s.cfg.Exec(
		`INSERT INTO targets(category_id,slug,title,host,proto,interval_s,packets,
		                     spacing_ms,timeout_ms,public,enabled,created_at,family,port,pin_ip,alerts_off,trace_hours,hide_host,keep_days,
		                     loss_warn,loss_crit,lat_factor,cert_off,dc_check,dns_name,dns_type,http_path,http_scheme)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.CategoryID, t.Slug, t.Title, t.Host, t.Proto, t.IntervalS, t.Packets,
		t.SpacingMs, t.TimeoutMs, b2i(t.Public), b2i(t.Enabled), time.Now().Unix(), t.Family, t.Port,
		t.PinIP, b2i(t.AlertsOff), t.TraceHours, b2i(t.HideHost), t.KeepDays,
		t.LossWarn, t.LossCrit, t.LatFactor, b2i(t.CertOff), t.DCCheck, t.DNSName, t.DNSType, t.HTTPPath, t.HTTPScheme)
	if err != nil {
		return 0, slugError(err, t.Slug)
	}
	s.notifyTargets()
	return res.LastInsertId()
}

// ArchiveTarget replaces deletion: the measurements stay attached to this
// target, its name becomes free again, and its identifier stays taken — SQLite
// would otherwise hand the same one to the next target, which would then
// inherit this one's history.
func (s *Store) ArchiveTarget(id int64) error {
	t, err := s.TargetByID(id)
	if err != nil {
		return err
	}
	if t.ArchivedAt != 0 {
		return fmt.Errorf("this target is already archived")
	}
	now := time.Now().Unix()
	stamp := time.Unix(now, 0).UTC().Format("2006-01-02")
	slug := fmt.Sprintf("%s-histo-%d", t.Slug, now)
	if len(slug) > 120 {
		slug = slug[len(slug)-120:]
	}
	_, err = s.cfg.Exec(`UPDATE targets SET slug=?, title=?, enabled=0, public=0,
	                     alerts_off=1, archived_at=? WHERE id=?`,
		slug, fmt.Sprintf("%s (archived %s)", t.Title, stamp), now, id)
	s.notifyTargets()
	return err
}

// ArchivedTargets lists what was archived, most recent first.
func (s *Store) ArchivedTargets() ([]*Target, error) {
	rows, err := s.cfg.Query(
		`SELECT ` + targetCols + `
		   FROM targets WHERE archived_at>0 ORDER BY archived_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTargets(rows)
}

// PurgeTarget removes an archived target and every measurement attached to
// it. Deliberate and irreversible, which is why it is a separate action.
func (s *Store) PurgeTarget(id int64) error {
	t, err := s.TargetByID(id)
	if err != nil {
		return err
	}
	if t.ArchivedAt == 0 {
		return fmt.Errorf("archive this target first")
	}
	for _, q := range []string{
		`DELETE FROM samples WHERE target_id=?`, `DELETE FROM roll_1m WHERE target_id=?`,
		`DELETE FROM roll_5m WHERE target_id=?`, `DELETE FROM roll_1h WHERE target_id=?`,
		`DELETE FROM roll_1d WHERE target_id=?`, `DELETE FROM live WHERE target_id=?`,
		`DELETE FROM traceroutes WHERE target_id=?`, `DELETE FROM target_errors WHERE target_id=?`,
		`DELETE FROM target_addresses WHERE target_id=?`,
	} {
		s.mxw.Exec(q, id)
	}
	// local_incidents has no foreign key, and SQLite may hand a purged id to
	// the next target created: left behind, these would become its own.
	s.cfg.Exec(`DELETE FROM local_incidents WHERE target_id=?`, id)
	_, err = s.cfg.Exec(`DELETE FROM targets WHERE id=?`, id)
	s.notifyTargets()
	return err
}

// notifyTargets reveille le cache des cibles de la sonde apres une
// modification, sans jamais bloquer l'appelant.
func (s *Store) notifyTargets() {
	s.gen.Add(1)
	select {
	case s.targetsChanged <- struct{}{}:
	default:
	}
}

func (s *Store) Setting(key, def string) string {
	var v string
	if err := s.cfg.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.cfg.Exec(
		`INSERT INTO settings(key,value) VALUES(?,?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func ptr(v float64) *float64 { return &v }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ------------------------------------------------------------- ingestion

type Measurement struct {
	TargetID int64     `json:"target_id"`
	ProbeID  int64     `json:"probe_id"`
	TS       int64     `json:"ts"` // epoch secondes
	Sent     int       `json:"sent"`
	Lost     int       `json:"lost"`
	RTTus    []float64 `json:"rtt_us"`
	Err      string    `json:"err,omitempty"`
	IP       string    `json:"ip,omitempty"` // adresse reellement sondee
}

// TargetAddresses returns the addresses each target was actually probed
// at recently. A name that answers from several addresses means the graph
// mixes different machines.
func (s *Store) TargetAddresses(since int64) map[int64][]string {
	out := map[int64][]string{}
	rows, err := s.mx.Query(`SELECT target_id,ip FROM target_addresses
	                         WHERE last_seen>=? ORDER BY last_seen DESC`, since)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var ip string
		if rows.Scan(&id, &ip) == nil {
			out[id] = append(out[id], ip)
		}
	}
	return out
}

// TargetError keeps the last reason a target could not be measured, so the
// back-office can say why instead of only showing 100 % loss.
type TargetError struct {
	TS  int64  `json:"ts"`
	Err string `json:"err"`
}

func (s *Store) SetTargetError(id int64, ts int64, msg string) {
	if msg == "" {
		s.mxw.Exec(`DELETE FROM target_errors WHERE target_id=?`, id)
		return
	}
	s.mxw.Exec(`INSERT INTO target_errors(target_id,ts,err) VALUES(?,?,?)
	            ON CONFLICT(target_id) DO UPDATE SET ts=excluded.ts, err=excluded.err`, id, ts, msg)
}

func (s *Store) TargetErrors() map[int64]TargetError {
	out := map[int64]TargetError{}
	rows, err := s.mx.Query(`SELECT target_id,ts,err FROM target_errors`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var e TargetError
		if rows.Scan(&id, &e.TS, &e.Err) == nil {
			out[id] = e
		}
	}
	return out
}

// Record writes one measurement. It delegates to the batch path rather
// than repeating the insert: there used to be two copies of this SQL, one
// used by the probe and one used by the tests, and a column added to the
// tested copy alone was written nowhere in production while every test
// passed. One path, exercised by both.
func (s *Store) Record(m Measurement) error {
	return s.RecordBatch([]queuedMeasure{{m: m, host: m.IP}})
}

// downOf reports whether a pass was silent: not a single packet came back.
// That is the event availability counts, and it is not the same as packet
// loss — a pass losing four packets out of five still proves the target
// answers, and counts as available.
func downOf(m Measurement) int {
	if m.Sent > 0 && m.Lost >= m.Sent {
		return 1
	}
	return 0
}

// --------------------------------------------------------------- rollups

type aggKey struct {
	target, probe, bucket int64
}

type agg struct {
	sent, lost, cnt      int64
	passes, down         int64
	min, max, sum, sumsq float64
	sk                   *Sketch
}

// RollupRange recalcule les buckets de dst a partir de src sur la
// plage [from, to]. Le recalcul integral est volontaire : il est
// idempotent, il rattrape une sonde en retard qui envoie des donnees
// anciennes, et il coute quelques millisecondes.
func (s *Store) RollupRange(src, dst string, secs, from, to int64) error {
	// Read from the start of the destination bucket that contains `from`,
	// not from `from` itself. The delete below clears whole buckets, so a
	// read that started mid-bucket would rebuild that bucket from part of
	// its source — and when no source row falls in the remaining part, it
	// would not rebuild it at all. Since the aligned bound advances one
	// bucket at a time while `from` sweeps continuously, that is exactly
	// what erased the trailing bucket just before the window left it, and
	// why a tier never held more than its own rebuild window (#68).
	from -= mod(from, secs)
	rows, err := s.mx.Query(fmt.Sprintf(
		`SELECT target_id,probe_id,bucket,sent,lost,cnt,min_us,max_us,
		        sum_us,sumsq_us,sketch,passes,down
		   FROM %s WHERE bucket>=? AND bucket<?`, src), from, to)
	if err != nil {
		return err
	}

	acc := map[aggKey]*agg{}
	for rows.Next() {
		var k aggKey
		var sent, lost, cnt, passes, down int64
		var mn, mx, sum, sumsq float64
		var blob []byte
		if err := rows.Scan(&k.target, &k.probe, &k.bucket, &sent, &lost, &cnt,
			&mn, &mx, &sum, &sumsq, &blob, &passes, &down); err != nil {
			rows.Close()
			return err
		}
		k.bucket = k.bucket - mod(k.bucket, secs)
		a := acc[k]
		if a == nil {
			a = &agg{min: math.Inf(1), sk: NewSketch()}
			acc[k] = a
		}
		a.sent += sent
		a.lost += lost
		a.cnt += cnt
		a.passes += passes
		a.down += down
		a.sum += sum
		a.sumsq += sumsq
		if cnt > 0 {
			if mn < a.min {
				a.min = mn
			}
			if mx > a.max {
				a.max = mx
			}
		}
		a.sk.Merge(UnmarshalSketch(blob))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	tx, err := s.mxw.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(fmt.Sprintf(
		`DELETE FROM %s WHERE bucket>=? AND bucket<?`, dst),
		from, to); err != nil {
		return err
	}
	stmt, err := tx.Prepare(fmt.Sprintf(
		`INSERT INTO %s(target_id,probe_id,bucket,sent,lost,cnt,
		                min_us,max_us,sum_us,sumsq_us,sketch,passes,down)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, dst))
	if err != nil {
		return err
	}
	defer stmt.Close()
	for k, a := range acc {
		mn := a.min
		if math.IsInf(mn, 1) {
			mn = 0
		}
		if _, err := stmt.Exec(k.target, k.probe, k.bucket, a.sent, a.lost,
			a.cnt, mn, a.max, a.sum, a.sumsq, a.sk.MarshalBinary(),
			a.passes, a.down); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func mod(a, b int64) int64 {
	if b <= 0 {
		return 0
	}
	m := a % b
	if m < 0 {
		m += b
	}
	return m
}

// RollupTick fait tourner toute la cascade sur une fenetre glissante
// suffisamment large pour absorber les retards de collecte.
func (s *Store) RollupTick(now int64) error {
	windows := []int64{2 * 3600, 6 * 3600, 3 * 86400, 3 * 86400}
	for i := 0; i+1 < len(cascade); i++ {
		src, dst := cascade[i], cascade[i+1]
		from := now - windows[i]
		if err := s.RollupRange(src.table, dst.table, dst.secs, from, now+dst.secs); err != nil {
			return fmt.Errorf("rollup %s->%s: %w", src.table, dst.table, err)
		}
	}
	return nil
}

// RollupBackfill extends a tier backwards over a period its source covers
// and it does not. RollupTick only ever rebuilds a recent window, which is
// right for keeping up but leaves nothing to recover history with: an
// instance that was stopped, that ran a version where the cascade leaked,
// or that is upgrading from one, keeps empty coarse tiers for ever and
// draws empty 3-month and 1-year views over data it actually holds (#68).
//
// One bounded chunk per call, newest missing span first, so the long views
// fill from the right-hand edge and the work never blocks a start-up.
// Returns true while there is more to do.
func (s *Store) RollupBackfill(now, chunk int64) (bool, error) {
	if chunk <= 0 {
		chunk = 7 * 86400
	}
	for i := 0; i+1 < len(cascade); i++ {
		src, dst := cascade[i], cascade[i+1]
		srcMin, ok := s.oldestBucket(src.table)
		if !ok {
			continue
		}
		// Never reach further back than the destination is allowed to keep,
		// or the next purge would undo the work.
		if dst.keep > 0 && srcMin < now-dst.keep {
			srcMin = now - dst.keep
		}
		dstMin, has := s.oldestBucket(dst.table)
		if !has {
			dstMin = now + dst.secs
		}
		dstMin -= mod(dstMin, dst.secs)
		if srcMin >= dstMin {
			continue // nothing older in the source than the tier already has
		}
		from := dstMin - chunk
		if from < srcMin {
			from = srcMin
		}
		if err := s.RollupRange(src.table, dst.table, dst.secs, from, dstMin); err != nil {
			return false, fmt.Errorf("backfill %s->%s: %w", src.table, dst.table, err)
		}
		return true, nil
	}
	return false, nil
}

func (s *Store) oldestBucket(table string) (int64, bool) {
	var b *int64
	if err := s.mx.QueryRow(fmt.Sprintf(
		`SELECT MIN(bucket) FROM %s`, table)).Scan(&b); err != nil || b == nil {
		return 0, false
	}
	return *b, true
}

func (s *Store) Purge(now int64) error {
	s.PurgeTraceroutes(now)
	// Per resolution, from the instance setting rather than from the
	// cascade's compiled `keep` (#115). The setting defaults to exactly those
	// values, so an instance that has never touched it purges what it always
	// purged; cascade.keep stays as the documentation of that default and is
	// no longer what decides.
	days := s.RetentionConfig().Days()
	for i, g := range cascade {
		if days[i] == 0 {
			continue // unlimited
		}
		if _, err := s.mxw.Exec(fmt.Sprintf(
			`DELETE FROM %s WHERE bucket < ?`, g.table),
			now-int64(days[i])*86400); err != nil {
			return err
		}
	}
	return s.purgePerTarget(now)
}

// A target's own limit applies whether or not it is archived, as it always
// has. Category limits apply only to live targets that were approved.
const targetRetentionQuery = `SELECT t.id, CASE WHEN t.keep_days > 0 THEN t.keep_days ELSE c.keep_days END
		FROM targets t LEFT JOIN categories c ON c.id=t.category_id
		WHERE (t.keep_days>0 OR (t.archived_at=0 AND t.keep_days=0
			AND t.retention_active=1 AND c.keep_days BETWEEN 1 AND 3650))`

func (s *Store) purgePerTarget(now int64) error {
	rows, err := s.cfg.Query(targetRetentionQuery)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var days int
		if err := rows.Scan(&id, &days); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.purgeTargetHistory(id, now); err != nil {
			return err
		}
	}
	return nil
}

// Config and measurements live in separate databases. Reserve the config
// writer for one target at a time so an archive or move cannot race a
// deletion based on an earlier scan. Readers can continue in WAL mode.
func (s *Store) purgeTargetHistory(id, now int64) error {
	ctx := context.Background()
	conn, err := s.cfg.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, "ROLLBACK")
	var days int
	err = conn.QueryRowContext(ctx, targetRetentionQuery+" AND t.id=?", id).Scan(&id, &days)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	tx, err := s.mxw.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cut := now - int64(days)*86400
	for _, tbl := range retentionTiers {
		if _, err := tx.Exec(fmt.Sprintf("DELETE FROM %s WHERE target_id=? AND bucket < ?", tbl), id, cut); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM traceroutes WHERE target_id=? AND ts < ?", id, cut); err != nil {
		return err
	}
	return tx.Commit()
}

// --------------------------------------------------------------- lecture

type Series struct {
	TargetID int64      `json:"target_id"`
	ProbeID  int64      `json:"probe_id"`
	Table    string     `json:"resolution"`
	StepS    int64      `json:"step_s"`
	T        []int64    `json:"t"`
	Med      []*float64 `json:"med"`
	P05      []*float64 `json:"p05"`
	P25      []*float64 `json:"p25"`
	P75      []*float64 `json:"p75"`
	P95      []*float64 `json:"p95"`
	Loss     []*float64 `json:"loss"`
	// EverMeasured distinguishes the two reasons a series comes back empty:
	// a target nothing has ever measured, and one measured outside the window
	// being looked at. Announcing the first when the second is true is what
	// made #114 report a target measured for weeks as never measured. Only
	// set when the series is empty, because that is the only time it decides
	// anything.
	EverMeasured bool `json:"ever_measured,omitempty"`
}

// pickTable chooses the finest resolution that yields a reasonable number of
// points for the requested span. This is what makes zooming transparent: the
// caller knows only from and to.
//
// It answers on the span alone, which is right for a window that ends now and
// wrong for one that does not: see pickTableFrom.
func pickTable(span int64) (string, int64) {
	switch {
	case span <= 6*3600:
		return "samples", 0
	case span <= 4*86400:
		return "roll_1m", 60
	case span <= 45*86400:
		return "roll_5m", 300
	case span <= 500*86400:
		return "roll_1h", 3600
	default:
		return "roll_1d", 86400
	}
}

// tierOf returns the index in cascade of a table named by pickTable.
func tierOf(table string) int {
	for i, g := range cascade {
		if g.table == table {
			return i
		}
	}
	return 0
}

// coveringTier starts at the desired resolution and moves to a coarser
// table if the purge policy cuts through the requested window. An empty
// result check alone misses a tier that still holds recent measurements.
func (c RetentionConfig) coveringTier(table string, from, now int64) int {
	days := c.Days()
	i := tierOf(table)
	for i+1 < len(cascade) && days[i] > 0 && from < now-int64(days[i])*86400 {
		i++
	}
	return i
}

func (c RetentionConfig) tierFrom(from, to, now int64) int {
	table, _ := pickTable(to - from)
	return c.coveringTier(table, from, now)
}

func (c RetentionConfig) pickTableFrom(from, to, now int64) (string, int64) {
	g := cascade[c.tierFrom(from, to, now)]
	return g.table, g.secs
}

type seriesRow struct {
	bucket, sent, lost, cnt int64
	sk                      *Sketch
}

// hasAnyMeasurement answers whether this probe ever measured this target, at
// any resolution and at any date. roll_1d is asked first and roll_1h second
// because they are kept for ever, so one of them holds a row whenever any
// table does, and they are the two smallest.
func (s *Store) hasAnyMeasurement(targetID, probeID int64) bool {
	for _, tbl := range []string{"roll_1d", "roll_1h", "roll_5m", "roll_1m", "samples"} {
		var one int64
		err := s.mx.QueryRow(fmt.Sprintf(
			`SELECT 1 FROM %s WHERE target_id=? AND probe_id=? LIMIT 1`, tbl),
			targetID, probeID).Scan(&one)
		if err == nil {
			return true
		}
	}
	return false
}

// seriesRows reads one tier over a window. Split out of Series so that the
// tier it reads can be decided by a loop rather than once at the top.
func (s *Store) seriesRows(table string, targetID, probeID, from, to int64) ([]seriesRow, error) {
	rows, err := s.mx.Query(fmt.Sprintf(
		`SELECT bucket,sent,lost,cnt,sketch FROM %s
		  WHERE target_id=? AND probe_id=? AND bucket>=? AND bucket<=?
		  ORDER BY bucket`, table), targetID, probeID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []seriesRow
	for rows.Next() {
		var r seriesRow
		var blob []byte
		if err := rows.Scan(&r.bucket, &r.sent, &r.lost, &r.cnt, &blob); err != nil {
			return nil, err
		}
		r.sk = UnmarshalSketch(blob)
		list = append(list, r)
	}
	return list, rows.Err()
}

// Series lit une serie a la resolution adaptee a la fenetre. maxPoints
// (0 = sans limite) fusionne les points consecutifs pour alleger la
// reponse, sans fausser les percentiles.
func (s *Store) Series(targetID, probeID, from, to int64, maxPoints int) (*Series, error) {
	return s.seriesWithRetention(targetID, probeID, from, to, maxPoints, s.RetentionConfig(), time.Now().Unix())
}

func (s *Store) seriesWithRetention(targetID, probeID, from, to int64, maxPoints int, retention RetentionConfig, now int64) (*Series, error) {
	// The nominal tier can still come back empty when the target carries its
	// own keep_days, which tierFrom cannot see. Walking on costs one indexed
	// query per coarser tier, and only in that case: a window that holds
	// anything stops on the first read.
	var table string
	var step int64
	var list []seriesRow
	for i := retention.tierFrom(from, to, now); ; i++ {
		table, step = cascade[i].table, cascade[i].secs
		rows, err := s.seriesRows(table, targetID, probeID, from, to)
		if err != nil {
			return nil, err
		}
		list = rows
		if len(list) > 0 || i+1 >= len(cascade) {
			break
		}
	}

	out := &Series{TargetID: targetID, ProbeID: probeID, Table: table, StepS: step,
		T: []int64{}, Med: []*float64{}, P05: []*float64{}, P25: []*float64{},
		P75: []*float64{}, P95: []*float64{}, Loss: []*float64{}}

	// One extra query, and only when there is nothing to draw: the page has
	// to say which kind of nothing this is.
	if len(list) == 0 {
		out.EverMeasured = s.hasAnyMeasurement(targetID, probeID)
	}

	list, factor := downsample(list, maxPoints)
	if factor > 1 && out.StepS > 0 {
		out.StepS *= int64(factor)
	}
	for _, r := range list {
		loss := 0.0
		if r.sent > 0 {
			loss = float64(r.lost) * 100 / float64(r.sent)
		}
		out.T = append(out.T, r.bucket)
		if r.cnt == 0 || r.sk.Count() == 0 {
			// JSON n'a pas de NaN : une valeur absente est un null,
			// que le traceur cote client dessine comme un trou.
			out.Med = append(out.Med, nil)
			out.P05 = append(out.P05, nil)
			out.P25 = append(out.P25, nil)
			out.P75 = append(out.P75, nil)
			out.P95 = append(out.P95, nil)
		} else {
			out.Med = append(out.Med, ptr(r.sk.Quantile(0.50)/1000))
			out.P05 = append(out.P05, ptr(r.sk.Quantile(0.05)/1000))
			out.P25 = append(out.P25, ptr(r.sk.Quantile(0.25)/1000))
			out.P75 = append(out.P75, ptr(r.sk.Quantile(0.75)/1000))
			out.P95 = append(out.P95, ptr(r.sk.Quantile(0.95)/1000))
		}
		out.Loss = append(out.Loss, ptr(loss))
	}
	return out, nil
}

type LiveRow struct {
	TargetID int64   `json:"target_id"`
	ProbeID  int64   `json:"probe_id"`
	TS       int64   `json:"ts"`
	MedMs    float64 `json:"med_ms"`
	P95Ms    float64 `json:"p95_ms"`
	LossPct  float64 `json:"loss_pct"`
}

func (s *Store) Live() ([]LiveRow, error) {
	rows, err := s.mx.Query(
		`SELECT target_id,probe_id,ts,med_us,p95_us,loss_pct FROM live`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LiveRow
	for rows.Next() {
		var r LiveRow
		var med, p95 float64
		if err := rows.Scan(&r.TargetID, &r.ProbeID, &r.TS, &med, &p95, &r.LossPct); err != nil {
			return nil, err
		}
		r.MedMs, r.P95Ms = med/1000, p95/1000
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TargetID < out[j].TargetID })
	return out, rows.Err()
}

// Charts alimente les pages "palmares" : pire mediane, pire perte.
type ChartRow struct {
	TargetID int64   `json:"target_id"`
	Title    string  `json:"title"`
	MedMs    float64 `json:"med_ms"`
	LossPct  float64 `json:"loss_pct"`
}

func (s *Store) Charts(from, to int64, limit int) ([]ChartRow, error) {
	rows, err := s.mx.Query(
		`SELECT target_id, SUM(sent), SUM(lost), SUM(sum_us), SUM(cnt)
		   FROM roll_1m WHERE bucket>=? AND bucket<=?
		  GROUP BY target_id`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ChartRow
	for rows.Next() {
		var id, sent, lost, cnt int64
		var sum float64
		if err := rows.Scan(&id, &sent, &lost, &sum, &cnt); err != nil {
			return nil, err
		}
		r := ChartRow{TargetID: id}
		if cnt > 0 {
			r.MedMs = sum / float64(cnt) / 1000
		}
		if sent > 0 {
			r.LossPct = float64(lost) * 100 / float64(sent)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if t, err := s.TargetByID(out[i].TargetID); err == nil {
			out[i].Title = t.Title
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LossPct != out[j].LossPct {
			return out[i].LossPct > out[j].LossPct
		}
		return out[i].MedMs > out[j].MedMs
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
