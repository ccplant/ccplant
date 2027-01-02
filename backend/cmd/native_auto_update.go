package cmd

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed nativeupdate/auto_update.py
var nativeUpdateScript []byte

//go:embed nativeupdate/ccplant-managed-linux-update.timer
var nativeUpdateTimer []byte

func nativeUpdateBase(paths nativeInstallPaths) string {
	return filepath.Join("/usr/local/libexec/ccplant-native", strings.TrimSuffix(filepath.Base(paths.service), ".service"))
}

func nativeUpdateUnit(paths nativeInstallPaths) string {
	return filepath.Join(filepath.Dir(paths.service), "ccplant-update-"+strings.TrimSuffix(filepath.Base(paths.service), ".service"))
}

func renderNativeUpdateService(paths nativeInstallPaths) string {
	unit := filepath.Base(paths.service)
	name := filepath.Base(nativeUpdateUnit(paths))
	base := nativeUpdateBase(paths)
	config := strconv.Quote(strings.ReplaceAll(paths.config, "%", "%%"))
	return fmt.Sprintf(`[Unit]
Description=Update idle CCPlant Native Session Manager
After=network-online.target %s

[Service]
Type=oneshot
ExecCondition=/usr/bin/systemctl is-active --quiet %s
ExecStart=/usr/bin/python3 -I %s/auto_update.py %s %s %s %s
Environment=CCPLANT_AUTO_UPDATE=0
Environment=XDG_CONFIG_HOME=/run/%s
RuntimeDirectory=%s
ProtectSystem=strict
ReadWritePaths=%s
ProtectHome=read-only
PrivateTmp=yes
NoNewPrivileges=yes
TimeoutStartSec=10min
`, unit, unit, base, unit, base, config, paths.credentials, name, name, base)
}

func writeNativeUpdateUnits(paths nativeInstallPaths) error {
	unit := nativeUpdateUnit(paths)
	if err := atomicWriteFile(filepath.Join(nativeUpdateBase(paths), "auto_update.py"), nativeUpdateScript, 0644); err != nil {
		return err
	}
	if err := atomicWriteFile(unit+".service", []byte(renderNativeUpdateService(paths)), 0644); err != nil {
		return err
	}
	return atomicWriteFile(unit+".timer", nativeUpdateTimer, 0644)
}

func removeNativeUpdateUnits(paths nativeInstallPaths) error {
	unit := nativeUpdateUnit(paths)
	if _, err := os.Stat(unit + ".timer"); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if err := runCommand("systemctl", "disable", "--now", filepath.Base(unit)+".timer"); err != nil {
		return err
	}
	// A oneshot unit stays in "activating" for the entire update.
	state, err := exec.Command("systemctl", "show", "--property=ActiveState", "--value", filepath.Base(unit)+".service").Output()
	if err != nil {
		return err
	}
	switch strings.TrimSpace(string(state)) {
	case "inactive", "failed":
	default:
		return fmt.Errorf("native auto-update still active, retry when it finishes")
	}
	for _, path := range []string{unit + ".timer", unit + ".service", filepath.Join(nativeUpdateBase(paths), "auto_update.py")} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return runCommand("systemctl", "daemon-reload")
}
