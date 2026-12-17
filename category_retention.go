package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Consent belongs to the targets in the preview. A new, moved, restored or
// newly inheriting target must never acquire it from its neighbours.
const categoryRetentionSchema = `
CREATE TABLE IF NOT EXISTS category_previews (
 category_id INTEGER PRIMARY KEY REFERENCES categories(id) ON DELETE CASCADE,
 token TEXT NOT NULL, expires INTEGER NOT NULL, digest TEXT NOT NULL, applied INTEGER NOT NULL DEFAULT 0
);
CREATE TRIGGER IF NOT EXISTS reset_target_retention
AFTER UPDATE OF category_id, archived_at, keep_days ON targets
WHEN NEW.category_id != OLD.category_id OR NEW.archived_at != OLD.archived_at OR NEW.keep_days != OLD.keep_days
BEGIN
 UPDATE targets SET retention_active=0 WHERE id=NEW.id;
 DELETE FROM category_previews WHERE category_id IN (OLD.category_id, NEW.category_id);
END;
CREATE TRIGGER IF NOT EXISTS reset_category_retention
AFTER UPDATE OF keep_days ON categories WHEN NEW.keep_days != OLD.keep_days
BEGIN
 UPDATE targets SET retention_active=0 WHERE category_id=NEW.id;
 DELETE FROM category_previews WHERE category_id=NEW.id;
END;`

type categoryPlan struct {
	Days    int               `json:"days"`
	Targets int               `json:"targets"`
	Changes []RetentionChange `json:"changes"`
	Token   string            `json:"token,omitempty"`
}

var errPreview = errors.New("retention preview missing, expired or changed; preview again")

// Only count losses beyond instance expiry. The daily tier is shown even
// when the estimate is zero, since it cannot be rebuilt from expired data.
func (s *Store) planCategory(tx *sql.Tx, id, now int64) (categoryPlan, string, error) {
	var p categoryPlan
	if err := tx.QueryRow("SELECT keep_days FROM categories WHERE id=?", id).Scan(&p.Days); err != nil {
		return p, "", err
	}
	if p.Days < 1 || p.Days > 3650 {
		return p, "", categoryInputError{errors.New("save a category retention of 1 to 3650 days first")}
	}
	rows, err := tx.Query(`SELECT id FROM targets WHERE category_id=? AND archived_at=0
 AND keep_days=0 AND retention_active=0 ORDER BY id`, id)
	if err != nil {
		return p, "", err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var tid int64
		if err := rows.Scan(&tid); err != nil {
			return p, "", err
		}
		ids = append(ids, tid)
	}
	if err := rows.Err(); err != nil {
		return p, "", err
	}
	p.Targets = len(ids)
	cur := s.RetentionConfig().Days()
	cut := now - int64(p.Days)*86400
	for i := 0; i <= len(retentionTiers); i++ {
		table, col, days := "traceroutes", "ts", traceRetentionDays
		if i < len(retentionTiers) {
			table, col, days = retentionTiers[i], "bucket", cur[i]
		}
		ch := RetentionChange{Table: table, From: humanDays(days), To: humanDays(days)}
		if days == 0 || days > p.Days {
			ch.To = humanDays(p.Days)
			q := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE target_id=? AND %s < ?", table, col)
			if days != 0 {
				q += " AND " + col + " >= ?"
			}
			for _, tid := range ids {
				args := []any{tid, cut}
				if days != 0 {
					args = append(args, now-int64(days)*86400)
				}
				var n int64
				if err := s.mx.QueryRow(q, args...).Scan(&n); err != nil {
					return p, "", err
				}
				ch.Rows += n
			}
		}
		p.Changes = append(p.Changes, ch)
	}
	data, err := json.Marshal([]any{id, ids, p})
	return p, hashToken(string(data)), err
}

// The last preview is valid for ten minutes. Recheck the scope and row
// counts at apply time. Replaying an applied token never enrols new targets.
func (s *Store) categoryRetention(id, now int64, token string) (categoryPlan, error) {
	var p categoryPlan
	tx, err := s.cfg.Begin()
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	var want string
	if token != "" {
		var applied bool
		err = tx.QueryRow(`SELECT digest,applied FROM category_previews
   WHERE category_id=? AND token=? AND expires>?`, id, token, now).Scan(&want, &applied)
		if errors.Is(err, sql.ErrNoRows) {
			return p, errPreview
		}
		if err != nil || applied {
			return p, err
		}
	}
	p, digest, err := s.planCategory(tx, id, now)
	if err != nil {
		return p, err
	}
	if token == "" {
		p.Token = randomHex(24)
		_, err = tx.Exec(`INSERT OR REPLACE INTO category_previews(category_id,token,expires,digest)
   VALUES(?,?,?,?)`, id, p.Token, now+600, digest)
	} else {
		if digest != want {
			return p, errPreview
		}
		_, err = tx.Exec(`UPDATE targets SET retention_active=1 WHERE category_id=?
   AND archived_at=0 AND keep_days=0 AND retention_active=0`, id)
		if err == nil {
			_, err = tx.Exec("UPDATE category_previews SET applied=1 WHERE category_id=?", id)
		}
	}
	if err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func (a *API) categoryRetention(w http.ResponseWriter, r *http.Request, u *User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeErr(w, 400, "invalid identifier")
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if r.Method == http.MethodPut {
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Token == "" {
			writeErr(w, 400, "preview token required")
			return
		}
	}
	p, err := a.store.categoryRetention(id, time.Now().Unix(), in.Token)
	if errors.Is(err, errPreview) {
		writeErr(w, 409, err.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "category not found")
		return
	}
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	cachePrivate(w)
	if in.Token != "" {
		if p.Targets > 0 {
			a.store.Audit(u, clientIP(r), "retention_apply", "category", r.PathValue("id"))
		}
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, p)
}
