package postgres

import (
	"net"
	"net/url"
	"time"

	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jmoiron/sqlx"
	"github.com/labib0x9/ffgif/config"
	_ "github.com/lib/pq"
)

func NewPostgresConn(cfg *config.PostgreSQL) *sqlx.DB {
	dbSource := newConnectionString(cfg)
	conn, err := sqlx.Connect("postgres", dbSource)
	if err != nil {
		panic(err)
	}
	conn.SetMaxOpenConns(25)
	conn.SetMaxIdleConns(25)
	conn.SetConnMaxIdleTime(20 * time.Minute)
	return conn
}

func newConnectionString(cfg *config.PostgreSQL) string {
	return dsn(cfg.User, cfg.Pass, cfg, cfg.DatabaseName)
}

func newSuperConnectionString(cfg *config.PostgreSQL) string {
	return dsn(cfg.SuperUser, cfg.SuperPass, cfg, cfg.SuperDatabase)
}

// dsn builds a connection URL with the credentials escaped, so a password
// containing '@', ':' or '/' does not break it.
func dsn(user, pass string, cfg *config.PostgreSQL, database string) string {
	u := url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(cfg.Addr, cfg.Port),
		Path:     "/" + database,
		RawQuery: url.Values{"sslmode": {cfg.SslMode}}.Encode(),
	}
	if pass != "" {
		u.User = url.UserPassword(user, pass)
	} else {
		u.User = url.User(user)
	}
	return u.String()
}

func NewPostgresSuperConn(cfg *config.PostgreSQL) *sqlx.DB {
	conn, err := sqlx.Connect("postgres", newSuperConnectionString(cfg))
	if err != nil {
		panic(err)
	}
	return conn
}
