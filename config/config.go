package config

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	"github.com/spf13/viper"
)

type PostgreSQL struct {
	User          string
	Pass          string
	Port          string
	Addr          string
	DatabaseName  string
	SslMode       string
	SuperUser     string
	SuperPass     string
	SuperDatabase string
}

type Redis struct {
	Addr string
	Pass string
	User string
}

type Minio struct {
	Endpoint       string
	PublicEndpoint string
	RootUser       string
	RootPass       string
	PresignedUser  string
	PresignedPass  string
	TempBucket     string
	StorageBucket  string
	TTL            int
	MaxUploadBytes int64
	Secure         bool
	ExchangeQueue  string
	Allowed        []string
}

type RabbitMq struct {
	Addr string
	User string
	Pass string
}

type SMTP struct {
	Host string
	Port int
	User string
	Pass string
}

type Config struct {
	Version    string
	Addr       string
	Port       int
	Service    string
	JwtSecret  []byte
	BcryptCost int
	HashPepper string
	PostgreSQL *PostgreSQL
	Redis      *Redis
	Email      string
	SMTP       *SMTP
	Minio      *Minio
	RabbitMq   *RabbitMq
	// PublicURL is the frontend's origin (deployed separately from this
	// API). Links in emails point here, e.g. https://ffgif.example.com.
	PublicURL string
	// TrustProxy makes the rate limiter key clients by X-Forwarded-For.
	// Only enable it behind a reverse proxy that sets that header.
	TrustProxy bool
}

// ValidateAPI reports settings the API server needs that are missing.
func (c *Config) ValidateAPI() error {
	var missing []string
	// // Don't remove this check. later it is needed.
	// if len(c.JwtSecret) < 32 {
	// 	missing = append(missing, "JWT_SECRET (at least 32 bytes)")
	// }
	if c.HashPepper == "" {
		missing = append(missing, "HASH_PEPPER")
	}
	return missingErr(missing)
}

// ValidateWorker reports settings the worker needs that are missing.
func (c *Config) ValidateWorker() error {
	var missing []string
	if c.SMTP == nil || c.SMTP.Host == "" || c.SMTP.User == "" || c.SMTP.Pass == "" {
		missing = append(missing, "SMTP_HOST/SMTP_USER/SMTP_PASS")
	}
	if c.Email == "" {
		missing = append(missing, "EMAIL")
	}
	return missingErr(missing)
}

func missingErr(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("missing or invalid configuration: %s", strings.Join(missing, ", "))
}

var (
	configuration *Config
	once          sync.Once
)

func loadConfig() {
	viper.SetConfigFile(".env")
	if err := viper.ReadInConfig(); err != nil {
		if !os.IsNotExist(err) && !errors.As(err, &viper.ConfigFileNotFoundError{}) {
			var pathErr *os.PathError
			if !errors.As(err, &pathErr) {
				log.Panic(err)
			}
		}
	}

	viper.AutomaticEnv()
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	// defaults for optional values
	viper.SetDefault("BCRYPT_COST", 12)
	viper.SetDefault("PG_SSLMODE", "disable")
	viper.SetDefault("MINIO_TEMP_BUCKET_TTL_DAYS", 1)
	viper.SetDefault("ADDR", "0.0.0.0")
	viper.SetDefault("MINIO_MAX_UPLOAD_BYTES", int64(104857600)) // 100MB
	viper.SetDefault("MINIO_USE_TLS", false)
	viper.SetDefault("PORT", 8080)
	viper.SetDefault("SMTP_PORT", 587)
	viper.SetDefault("TRUST_PROXY", false)
	viper.SetDefault("APP_PUBLIC_URL", "http://localhost:3000")

	required := func(key string) string {
		val := viper.GetString(key)
		if val == "" {
			log.Fatalf("missing required configuration: %s", key)
		}
		return val
	}

	origins := strings.Split(required("MINIO_API_CORS_ALLOW_ORIGIN"), ",")
	for i := range origins {
		origins[i] = strings.TrimSpace(origins[i])
	}

	presignedUser := viper.GetString("MINIO_PRESIGNED_USER")
	if presignedUser == "" {
		presignedUser = required("MINIO_ROOT_USER")
	}
	presignedPass := viper.GetString("MINIO_PRESIGNED_PASSWORD")
	if presignedPass == "" {
		presignedPass = required("MINIO_ROOT_PASSWORD")
	}

	configuration = &Config{
		Version:    required("VERSION"),
		Addr:       viper.GetString("ADDR"),
		Port:       viper.GetInt("PORT"),
		Service:    required("SERVICE_NAME"),
		JwtSecret:  []byte(viper.GetString("JWT_SECRET")),
		BcryptCost: viper.GetInt("BCRYPT_COST"),
		HashPepper: viper.GetString("HASH_PEPPER"),
		TrustProxy: viper.GetBool("TRUST_PROXY"),
		PublicURL:  strings.TrimRight(viper.GetString("APP_PUBLIC_URL"), "/"),
		PostgreSQL: &PostgreSQL{
			User:          required("PG_USER"),
			Pass:          required("PG_PASSWORD"),
			Port:          required("PG_PORT"),
			Addr:          required("PG_ADDRESS"),
			DatabaseName:  required("PG_NAME"),
			SslMode:       viper.GetString("PG_SSLMODE"),
			SuperUser:     viper.GetString("PG_SUPERUSER"),
			SuperPass:     viper.GetString("PG_SUPERPASSWORD"),
			SuperDatabase: viper.GetString("PG_SUPERDB"),
		},
		Redis: &Redis{
			Addr: required("REDIS_ADDR"),
			User: viper.GetString("REDIS_USER"),
			Pass: viper.GetString("REDIS_PASSWORD"),
		},
		Email: viper.GetString("EMAIL"),
		Minio: &Minio{
			Endpoint:       required("MINIO_ADDR"),
			PublicEndpoint: required("MINIO_PUBLIC_ENDPOINT"),
			RootUser:       required("MINIO_ROOT_USER"),
			RootPass:       required("MINIO_ROOT_PASSWORD"),
			PresignedUser:  presignedUser,
			PresignedPass:  presignedPass,
			StorageBucket:  required("MINIO_PERSIST_BUCKET"),
			TempBucket:     required("MINIO_TEMP_BUCKET"),
			TTL:            viper.GetInt("MINIO_TEMP_BUCKET_TTL_DAYS"),
			MaxUploadBytes: viper.GetInt64("MINIO_MAX_UPLOAD_BYTES"),
			Secure:         viper.GetBool("MINIO_USE_TLS"),
			ExchangeQueue:  required("MINIO_NOTIFY_EXCHANGE"),
			Allowed:        origins,
		},
		RabbitMq: &RabbitMq{
			Addr: required("RMQ_ADDR"),
			User: required("RMQ_USER"),
			Pass: required("RMQ_PASS"),
		},
		SMTP: &SMTP{
			Host: viper.GetString("SMTP_HOST"),
			Port: viper.GetInt("SMTP_PORT"),
			User: viper.GetString("SMTP_USER"),
			Pass: viper.GetString("SMTP_PASS"),
		},
	}
}

func GetConfig() *Config {
	once.Do(func() {
		loadConfig()
	})
	return configuration
}
