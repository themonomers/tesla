package vehicle

import (
	"fmt"
)

// Script to clean up crontabs created for Tesla Climate, Charge Check, and
// Software Update.  Should be set to run in the middle of the day as all
// the crontabs are set for evening or early morning.
func RemoveTeslaCron() {
	for _, vehicle := range []string{"m3", "mx"} {
		DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
			"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("start", vehicle, "precondition")))
		DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
			"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("stop", vehicle, "precondition")))

		DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
			"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("check", vehicle, "charge")))

		DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
			"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("schedule", vehicle, "softwareupdate")))
	}
}
