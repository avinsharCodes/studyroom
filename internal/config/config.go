package config

import (
	"os"
	"strings"
)

// Config holds runtime settings for the StudyRoom server.
type Config struct {
	Addr        string
	DBPath      string
	UploadDir   string
	TrustProxy  bool
	STUNServers []string
	TURNURL     string
	TURNUser    string
	TURNPass    string
}

// LoadFromEnv returns Config populated from environment variables with local defaults.
func LoadFromEnv() Config {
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
		TrustProxy:  os.Getenv("STUDYROOM_TRUST_PROXY") == "1",
		STUNServers: stunServers,
		TURNURL:     strings.TrimSpace(os.Getenv("TURN_URL")),
		TURNUser:    strings.TrimSpace(os.Getenv("TURN_USER")),
		TURNPass:    strings.TrimSpace(os.Getenv("TURN_PASS")),
	}
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
