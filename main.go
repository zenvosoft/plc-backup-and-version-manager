// Command plc-backup-and-version-manager keeps the programs of controllers,
// compares them with what runs in the machines, and says what is missing.
package main

import (
	"log"
	"os"
	"path/filepath"

	"zenvosoft.com/plc-backup-and-version-manager/internal/domain"
	"zenvosoft.com/plc-backup-and-version-manager/internal/files"
	"zenvosoft.com/plc-backup-and-version-manager/internal/handlers"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/auth"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/web"
	"zenvosoft.com/plc-backup-and-version-manager/ui"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	app, err := web.New(web.Config{
		Name:      "PLC Backup and Versions",
		Tagline:   "Keeps the program of every controller, shows what changed block by block, and notices when a machine runs something else.",
		Accent:    "#4338ca",
		Port:      8044,
		RoleNames: map[string]string{auth.Operator: "Maintenance technician", auth.Supervisor: "Controls engineer"},
		Nav: []web.NavItem{
			{Label: "Dashboard", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Devices", Path: "/devices", Role: auth.Viewer},
			{Label: "Backups", Path: "/backups", Role: auth.Viewer},
			{Label: "Backup folder", Path: "/folder", Role: auth.Operator},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		return err
	}
	data := env("DATA_DIR", "data")
	store, err := files.Open(env("FILES_DIR", filepath.Join(data, "files")))
	if err != nil {
		return err
	}
	svc := domain.New(app.DB, app.Audit, store, env("DROP_DIR", filepath.Join(data, "incoming")))
	handlers.Register(app, svc)
	app.OnStart(svc.Start)
	return app.Run()
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
