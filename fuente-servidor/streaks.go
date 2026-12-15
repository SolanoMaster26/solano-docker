package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"
	_ "time/tzdata"
)

const streakCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func initStreakDatabase() error {
	url := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if url == "" {
		return errors.New("DATABASE_URL is not configured")
	}
	db, err := sql.Open("pgx", url)
	if err != nil { return err }
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(30 * time.Minute)
	ctx, cancel := contextWithTimeout(15 * time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil { _ = db.Close(); return err }
	const schema = `
CREATE TABLE IF NOT EXISTS sol_shared_streaks (
  code CHAR(6) PRIMARY KEY,
  pet_name TEXT NOT NULL,
  timezone TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS sol_shared_streak_members (
  code CHAR(6) NOT NULL REFERENCES sol_shared_streaks(code) ON DELETE CASCADE,
  member_id TEXT NOT NULL,
  token_hash CHAR(64) NOT NULL UNIQUE,
  nickname TEXT NOT NULL,
  joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (code, member_id)
);
CREATE TABLE IF NOT EXISTS sol_shared_streak_checkins (
  code CHAR(6) NOT NULL,
  member_id TEXT NOT NULL,
  day DATE NOT NULL,
  source TEXT NOT NULL CHECK (source IN ('app','tiktok')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (code, member_id, day),
  FOREIGN KEY (code, member_id) REFERENCES sol_shared_streak_members(code, member_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS sol_shared_streak_checkins_days ON sol_shared_streak_checkins(code, day);
`
	if _, err := db.ExecContext(ctx, schema); err != nil { _ = db.Close(); return err }
	streakDB = db
	return nil
}

// Kept as a tiny helper to make startup's database timeout explicit.
func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) { return context.WithTimeout(context.Background(), d) }

type streakCreateRequest struct { MemberID string `json:"memberId"`; Nickname string `json:"nickname"`; PetName string `json:"petName"`; Timezone string `json:"timezone"` }
type streakJoinRequest struct { MemberID string `json:"memberId"`; Nickname string `json:"nickname"` }
type streakCheckinRequest struct { Source string `json:"source"` }
type streakMemberView struct { Nickname string `json:"nickname"`; CheckedInToday bool `json:"checkedInToday"`; Source string `json:"source,omitempty"` }
type streakView struct { Code string `json:"code"`; PetName string `json:"petName"`; Members []streakMemberView `json:"members"`; SharedDays int `json:"sharedDays"`; CurrentStreak int `json:"currentStreak"`; PetLevel int `json:"petLevel"`; CheckedInToday bool `json:"checkedInToday"` }
type streakAuthView struct { Code string `json:"code"`; Token string `json:"token"`; Streak streakView `json:"streak"` }

func streakReady(w http.ResponseWriter) bool {
	if streakDB != nil { return true }
	jsonError(w, http.StatusServiceUnavailable, "streaks_unavailable", "Shared streaks are not configured on this server.")
	return false
}

func allowStreakRequest(w http.ResponseWriter, r *http.Request) bool {
	if streakLimiter.Allow(clientIP(r)) { return true }
	jsonError(w, http.StatusTooManyRequests, "rate_limited", "Too many streak requests from this address.")
	return false
}

func cleanShort(s string, max int) string { s = strings.Join(strings.Fields(s), " "); if len([]rune(s)) > max { s = string([]rune(s)[:max]) }; return s }
func randomStreakValue(n int, alphabet string) (string, error) { b := make([]byte, n); if _, err := rand.Read(b); err != nil { return "", err }; for i := range b { b[i] = alphabet[int(b[i])%len(alphabet)] }; return string(b), nil }
func hashStreakToken(token string) string { h := sha256.Sum256([]byte(token)); return hex.EncodeToString(h[:]) }

func handleCreateStreak(w http.ResponseWriter, r *http.Request) {
	if !streakReady(w) { return }
	if !allowStreakRequest(w, r) { return }
	var body streakCreateRequest
	if !decodeJSONBody(w, r, &body) { return }
	body.MemberID, body.Nickname, body.PetName = cleanShort(body.MemberID, 64), cleanShort(body.Nickname, 24), cleanShort(body.PetName, 24)
	if body.MemberID == "" || body.Nickname == "" || body.PetName == "" { jsonError(w, 422, "invalid_request", "memberId, nickname and petName are required."); return }
	if body.Timezone == "" { body.Timezone = "America/Guatemala" }
	if _, err := time.LoadLocation(body.Timezone); err != nil { jsonError(w, 422, "invalid_timezone", "timezone is invalid."); return }
	ctx, cancel := contextWithTimeout(5 * time.Second); defer cancel()
	var count int
	if err := streakDB.QueryRowContext(ctx, `SELECT count(*) FROM sol_shared_streak_members WHERE member_id=$1`, body.MemberID).Scan(&count); err != nil { jsonError(w, 500, "database_error", "Could not create streak."); return }
	if count >= 3 { jsonError(w, 409, "streak_limit", "You can be in up to three shared streaks."); return }
	token, err := randomStreakValue(32, "0123456789abcdef"); if err != nil { jsonError(w, 500, "random_error", "Could not create streak."); return }
	for attempt := 0; attempt < 3; attempt++ {
		code, err := randomStreakValue(6, streakCodeAlphabet); if err != nil { jsonError(w, 500, "random_error", "Could not create streak."); return }
		tx, err := streakDB.BeginTx(ctx, nil); if err != nil { jsonError(w, 500, "database_error", "Could not create streak."); return }
		_, err = tx.ExecContext(ctx, `INSERT INTO sol_shared_streaks(code,pet_name,timezone) VALUES($1,$2,$3)`, code, body.PetName, body.Timezone)
		if err == nil { _, err = tx.ExecContext(ctx, `INSERT INTO sol_shared_streak_members(code,member_id,token_hash,nickname) VALUES($1,$2,$3,$4)`, code, body.MemberID, hashStreakToken(token), body.Nickname) }
		if err == nil { err = tx.Commit() } else { _ = tx.Rollback() }
		if err == nil { view, _ := loadStreak(ctx, code, body.MemberID); jsonResponse(w, 201, streakAuthView{Code: code, Token: token, Streak: view}); return }
		_ = tx.Rollback()
	}
	jsonError(w, 500, "database_error", "Could not create streak.")
}

func handleJoinStreak(w http.ResponseWriter, r *http.Request) {
	if !streakReady(w) { return }
	if !allowStreakRequest(w, r) { return }
	var body streakJoinRequest; if !decodeJSONBody(w, r, &body) { return }
	body.MemberID, body.Nickname = cleanShort(body.MemberID, 64), cleanShort(body.Nickname, 24)
	if body.MemberID == "" || body.Nickname == "" { jsonError(w, 422, "invalid_request", "memberId and nickname are required."); return }
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	if len(code) != 6 { jsonError(w, 404, "not_found", "Streak code was not found."); return }
	ctx, cancel := contextWithTimeout(5*time.Second); defer cancel()
	var count int
	if err := streakDB.QueryRowContext(ctx, `SELECT count(*) FROM sol_shared_streak_members WHERE member_id=$1`, body.MemberID).Scan(&count); err != nil { jsonError(w, 500, "database_error", "Could not join streak."); return }
	if count >= 3 { jsonError(w, 409, "streak_limit", "You can be in up to three shared streaks."); return }
	token, err := randomStreakValue(32, "0123456789abcdef"); if err != nil { jsonError(w, 500, "random_error", "Could not join streak."); return }
	result, err := streakDB.ExecContext(ctx, `INSERT INTO sol_shared_streak_members(code,member_id,token_hash,nickname) SELECT code,$2,$3,$4 FROM sol_shared_streaks WHERE code=$1 AND (SELECT count(*) FROM sol_shared_streak_members WHERE code=$1)<2`, code, body.MemberID, hashStreakToken(token), body.Nickname)
	if err != nil { jsonError(w, 409, "already_joined_or_full", "This streak is full or this device already joined it."); return }
	if n, _ := result.RowsAffected(); n == 0 { jsonError(w, 409, "already_joined_or_full", "This streak is full or the code was not found."); return }
	view, err := loadStreak(ctx, code, body.MemberID); if err != nil { jsonError(w, 404, "not_found", "Streak code was not found."); return }
	jsonResponse(w, 201, streakAuthView{Code: code, Token: token, Streak: view})
}

func authorizedMember(r *http.Request, code string) (string, error) {
	token := parseBearerToken(r); if token == "" { return "", errors.New("missing token") }
	var memberID string
	err := streakDB.QueryRow(`SELECT member_id FROM sol_shared_streak_members WHERE code=$1 AND token_hash=$2`, code, hashStreakToken(token)).Scan(&memberID)
	return memberID, err
}

// Deleting a shared streak removes it, its members, and check-ins for both people.
func handleDeleteStreak(w http.ResponseWriter, r *http.Request) {
	if !streakReady(w) { return }
	if !allowStreakRequest(w, r) { return }
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code")))
	token := parseBearerToken(r)
	if len(code) != 6 || token == "" {
		jsonError(w, http.StatusNotFound, "not_found", "Streak code was not found.")
		return
	}
	ctx, cancel := contextWithTimeout(5 * time.Second)
	defer cancel()
	result, err := streakDB.ExecContext(ctx, `DELETE FROM sol_shared_streaks WHERE code=$1 AND EXISTS (SELECT 1 FROM sol_shared_streak_members WHERE code=$1 AND token_hash=$2)`, code, hashStreakToken(token))
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "database_error", "Could not delete streak.")
		return
	}
	if count, _ := result.RowsAffected(); count == 0 {
		jsonError(w, http.StatusNotFound, "not_found", "Streak code was not found.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleGetStreak(w http.ResponseWriter, r *http.Request) {
	if !streakReady(w) { return }
	if !allowStreakRequest(w, r) { return }
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code"))); memberID, err := authorizedMember(r, code); if err != nil { jsonError(w, 401, "unauthorized", "A valid streak token is required."); return }
	ctx, cancel := contextWithTimeout(5*time.Second); defer cancel(); view, err := loadStreak(ctx, code, memberID); if err != nil { jsonError(w, 500, "database_error", "Could not load streak."); return }; jsonResponse(w, 200, view)
}

func handleStreakCheckin(w http.ResponseWriter, r *http.Request) {
	if !streakReady(w) { return }
	if !allowStreakRequest(w, r) { return }
	code := strings.ToUpper(strings.TrimSpace(r.PathValue("code"))); memberID, err := authorizedMember(r, code); if err != nil { jsonError(w, 401, "unauthorized", "A valid streak token is required."); return }
	var body streakCheckinRequest; if !decodeJSONBody(w, r, &body) { return }; if body.Source != "app" && body.Source != "tiktok" { jsonError(w, 422, "invalid_source", "source must be app or tiktok."); return }
	ctx, cancel := contextWithTimeout(5*time.Second); defer cancel()
	var timezone string; if err := streakDB.QueryRowContext(ctx, `SELECT timezone FROM sol_shared_streaks WHERE code=$1`, code).Scan(&timezone); err != nil { jsonError(w, 404, "not_found", "Streak code was not found."); return }
	loc, err := time.LoadLocation(timezone); if err != nil { loc = time.UTC }; day := time.Now().In(loc).Format("2006-01-02")
	_, err = streakDB.ExecContext(ctx, `INSERT INTO sol_shared_streak_checkins(code,member_id,day,source) VALUES($1,$2,$3,$4) ON CONFLICT(code,member_id,day) DO NOTHING`, code, memberID, day, body.Source)
	if err != nil { jsonError(w, 500, "database_error", "Could not save check-in."); return }; view, err := loadStreak(ctx, code, memberID); if err != nil { jsonError(w, 500, "database_error", "Could not load streak."); return }; jsonResponse(w, 200, view)
}

func loadStreak(ctx context.Context, code, viewer string) (streakView, error) {
	var view streakView; var timezone string
	if err := streakDB.QueryRowContext(ctx, `SELECT code,pet_name,timezone FROM sol_shared_streaks WHERE code=$1`, code).Scan(&view.Code,&view.PetName,&timezone); err != nil { return view, err }
	loc, err := time.LoadLocation(timezone); if err != nil { loc = time.UTC }; today := time.Now().In(loc).Format("2006-01-02")
	rows, err := streakDB.QueryContext(ctx, `SELECT m.member_id,m.nickname,COALESCE(c.day::text,''),COALESCE(c.source,'') FROM sol_shared_streak_members m LEFT JOIN sol_shared_streak_checkins c ON c.code=m.code AND c.member_id=m.member_id AND c.day=$2::date WHERE m.code=$1 ORDER BY m.joined_at`, code,today); if err != nil { return view,err }; defer rows.Close()
	allToday := true
	for rows.Next() { var id,name,day,source string; if err := rows.Scan(&id,&name,&day,&source); err != nil { return view,err }; checked := day==today; view.Members=append(view.Members,streakMemberView{Nickname:name,CheckedInToday:checked,Source:source}); if !checked { allToday=false }; if id==viewer { view.CheckedInToday=checked } }
	if err := rows.Err(); err != nil { return view,err }
	if len(view.Members)==0 { return view,sql.ErrNoRows }
	var sharedDays int; if err := streakDB.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT day FROM sol_shared_streak_checkins WHERE code=$1 GROUP BY day HAVING count(DISTINCT member_id)>=2) d`, code).Scan(&sharedDays); err != nil { return view,err }; view.SharedDays=sharedDays
	// Count backward from today only while both members checked in each day.
	var streak int; start := time.Now().In(loc); if !allToday { start=start.AddDate(0,0,-1) }
	for i:=0; i<3650; i++ { d:=start.AddDate(0,0,-i).Format("2006-01-02"); var both bool; e:=streakDB.QueryRowContext(ctx, `SELECT count(DISTINCT member_id)>=2 FROM sol_shared_streak_checkins WHERE code=$1 AND day=$2::date`, code,d).Scan(&both); if e!=nil { return view,e }; if !both { break }; streak++ }
	view.CurrentStreak=streak; view.PetLevel=1+sharedDays/7
	return view,nil
}

