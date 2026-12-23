package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
)

func initUpdaterPlugin() {
	mygo.Use(updater.Plugin)
}

func updaterMenuItem() *mygo.MenuItem {
	return updater.MenuItem()
}

func triggerCheckForUpdates() {
	updater.CheckForUpdates()
}

func setAutomaticUpdates(on bool) {
	updater.SetAutomaticChecks(on)
}
