package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for the StudyRoom server.
type Config struct {
	Addr        string
	DBPath      string
	UploadDir   string
	DocTTL      time.Duration // max lifetime for uploaded room docs before auto-delete
	EmptyTTL    time.Duration // max idle time before an empty room auto-closes
	TrustProxy  bool
	STUNServers []string
	TURNURL     string
	TURNUser    string
	TURNPass    string
}

// LoadFromEnv loads .env (if present) and returns Config from environment variables.
func LoadFromEnv() Config {
	loadDotEnv(".env")

	addr := getEnv("STUDYROOM_ADDR", ":8080")
	dbPath := getEnv("STUDYROOM_DB_PATH", "data/studyroom.db")
	uploadDir := getEnv("STUDYROOM_UPLOAD_DIR", "data/uploads")
	stunRaw := getEnv("STUDYROOM_STUN_SERVERS", "stun:stun.l.google.com:19302")

	var stunServers []string
	for _, s := range strings.Split(stunRaw, ",") {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			stunServers = append(stunServers, trimmed)
		}
	}

	return Config{
		Addr:        addr,
		DBPath:      dbPath,
		UploadDir:   uploadDir,
		DocTTL:      parseDocTTL(os.Getenv("STUDYROOM_DOC_TTL_HOURS")),
		EmptyTTL:    parseMinTTL(os.Getenv("STUDYROOM_EMPTY_ROOM_MINUTES"), 5),
		TrustProxy:  os.Getenv("STUDYROOM_TRUST_PROXY") == "1",
		STUNServers: stunServers,
		TURNURL:     strings.TrimSpace(os.Getenv("TURN_URL")),
		TURNUser:    strings.TrimSpace(os.Getenv("TURN_USER")),
		TURNPass:    strings.TrimSpace(os.Getenv("TURN_PASS")),
	}
}

// parseDocTTL parses hours from env; defaults to 24h (1 day max).
func parseDocTTL(raw string) time.Duration {
	hrs, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || hrs <= 0 {
		return 24 * time.Hour
	}
	return time.Duration(hrs * float64(time.Hour))
}

// parseMinTTL parses minutes from env with a positive fallback.
func parseMinTTL(raw string, defMin float64) time.Duration {
	mins, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || mins <= 0 {
		mins = defMin
	}
	return time.Duration(mins * float64(time.Minute))
}

// loadDotEnv sets env vars from a local .env file when not already set in process env.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
