// The PRO image carries this independent read-only check. It never calls Upgrade.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/go-sql-driver/mysql"
	"gopkg.in/yaml.v3"
)

func readVersion() (string, error) {
	var config struct {
		MySQL struct {
			User, Password, Address, Name string
		} `yaml:"mysql"`
	}
	raw, err := os.ReadFile("/opt/conf/config.yml")
	if err != nil {
		return "", err
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	m := config.MySQL
	if m.Name == "" || m.Address == "" || m.User == "" || m.Password == "" {
		return "", fmt.Errorf("incomplete configuration")
	}
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net, cfg.Addr, cfg.DBName = m.User, m.Password, "tcp", m.Address, m.Name
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 5*time.Second, 5*time.Second, 5*time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return "", err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var version string
	err = db.QueryRowContext(ctx, "SELECT conf_value FROM globalconfs WHERE conf_key='jimdb_version'").Scan(&version)
	return version, err
}

func main() {
	version, err := readVersion()
	if err != nil || !regexp.MustCompile("^[0-9]{8}$").MatchString(version) {
		fmt.Fprintln(os.Stderr, "cannot verify IM schema")
		os.Exit(1)
	}
	fmt.Println(version)
}
