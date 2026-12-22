package vehicle

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/themonomers/tesla/go/common"
	"google.golang.org/api/sheets/v4"
)

var GetTodayTime = common.GetTodayTime

var CLIMATE_ECO_MODE_OFF = "off"
var CLIMATE_MODE_HEAT = "heat"
var CLIMATE_MODE_COOL = "cool"

// Creates a trigger to precondition the cabin for the following morning,
// based on if the car is at the primary location and if "Eco Mode" is off
// similar to how Nest thermostats work for vacation scenarios.  With the
// new endpoints released, you can achieve the same functionality by setting
// scheduled departure for preconditioning.  I decided to keep this code
// running as I don't drive long distances so the added feature of
// preconditioning the battery, in addition to the cabin, is a waste of
// energy (entropy) for me.
func SetPrecondition(data map[string]any, eco_mode string, start_time time.Time) time.Time {
	vin := data["response"].(map[string]any)["vin"].(string)

	// check if eco mode is off first so we don't have to even call the
	// Tesla API if we don't have to
	if eco_mode == CLIMATE_ECO_MODE_OFF {
		// check if the car is with 0.25 miles of the primary location
		if IsVehicleAtPrimary(data) {
			// create precondition start crontab at preferred time tomorrow
			DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go "+
				"-%s >> /home/pi/tesla/go/cron.log 2>&1", GetInLineSub("start", vin, "precondition")))
			CreateCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go "+
				"-%s >> /home/pi/tesla/go/cron.log 2>&1", GetInLineSub("start", vin, "precondition")),
				start_time.Minute(),
				start_time.Hour(),
				start_time.Day(),
				int(start_time.Month()))
		}

		return start_time
	} else {
		return time.Time{}
	}
}

func StartM3Precondition() {
	startPrecondition(common.EncryptedCfg.Vehicle.M3Vin, 1)
}

func StartMXPrecondition() {
	startPrecondition(common.EncryptedCfg.Vehicle.MxVin, 11)
}

// Checks a Google Sheet for heating and cooling preferences and sends a command
// to precondition the car.  Includes seat heating preferences. Originally this
// just used the inside car temp but to also account for the outside temperature,
// it might be more comfortable for the occupants to look at the average of the
// two to determine when to pre-heat/cool.
//
// Trying to use a weather API instead of the inside or outside temp data from
// the cars.  The temp data from the cars don't seem to be accurate enough
// and not representative of passenger comfort of when to pre-heat/cool.
func startPrecondition(vin string, startColIdx int64) {
	// get configuration info
	srv := GetGoogleSheetService()
	climateConfig, err := srv.Spreadsheets.Values.Get(common.EncryptedCfg.Google.EvSpreadsheetId, "Climate!A3:U22").Do()
	if err != nil {
		slog.Error("startPrecondition(): srv.Spreadsheets.Values.Get(): " + err.Error())
	}

	// check if eco mode is on first so we don't have to even call the Tesla API if we don't have to
	if climateConfig.Values[19][startColIdx] != CLIMATE_ECO_MODE_OFF {
		return
	}

	// get today's day of week to compare against Google Sheet temp preferences for that day
	dayOfWeek := time.Now().Format("Monday")
	dowIndex := FindStringIn2DArray(climateConfig.Values, dayOfWeek)

	// get local weather
	wdata := common.GetCurrentWeather(common.EncryptedCfg.Vehicle.PrimaryLat, common.EncryptedCfg.Vehicle.PrimaryLng)

	// compare temp readings and threshold to determine heating or cooling temps to use
	var mode string
	var climatePreferences map[string]any
	configTempCold, _ := strconv.ParseFloat(climateConfig.Values[17][startColIdx].(string), 64)
	configTempHot, _ := strconv.ParseFloat(climateConfig.Values[18][startColIdx].(string), 64)

	if wdata["current"].(map[string]any)["temp"].(float64) < configTempCold {
		// check if the specific day is marked as "skip"
		if climateConfig.Values[dowIndex[0]][startColIdx+8] == CLIMATE_PRECONDITION_DAY_SKIP {
			return
		}

		// get pre-heat preferences
		climatePreferences = getClimatePreferences(climateConfig, dowIndex[0], startColIdx)

		mode = CLIMATE_MODE_HEAT
	} else if wdata["current"].(map[string]any)["temp"].(float64) > configTempHot {
		if climateConfig.Values[dowIndex[1]][startColIdx+8] == CLIMATE_PRECONDITION_DAY_SKIP {
			return
		}

		// get pre-cool preferences
		climatePreferences = getClimatePreferences(climateConfig, dowIndex[1], startColIdx)

		mode = CLIMATE_MODE_COOL
	} else {
		return // outside temp is within cold and hot thresholds so no preconditioning required; inside and outside car temp readings seem to be inaccurate until the HVAC runs
	}

	dTemp := climatePreferences["dTemp"].(float64)
	pTemp := climatePreferences["pTemp"].(float64)
	seatsClimateLevel := climatePreferences["seatsClimateLevel"].([]any)
	steeringWheelHeatingLevel := climatePreferences["steeringWheelHeatingLevel"].(string)
	stopTime := climatePreferences["stopTime"].(time.Time)

	// no need to execute the car is not at primary location
	var data map[string]any
	for {
		data = GetVehicleData(vin)

		if slices.Contains(getCheckListForClimate(data), nil) {
			slog.Warn(
				"Retry startPrecondition(), GetVehicleData() returned nil for one or more elements",
				"vin", vin,
				"data", data,
			)
			time.Sleep(WAIT_TIME * time.Second)
			continue
		}

		break
	}

	if IsVehicleAtPrimary(data) {
		// send command to start auto conditioning
		StartPrecondition(vin)

		// set driver and passenger temps
		SetTemp(vin, dTemp, pTemp)

		// set seat heating or cooling
		for seat, level := range []any(seatsClimateLevel) {
			if seat == 3 || level == nil || level == "" {
				continue // skip seat 3 as it's not used in the Google Sheet and skip any blank cells
			}

			if level.(string) == "auto" {
				SetSeatClimateAuto(vin, true, seat+1)
			} else {
				switch mode {
				case CLIMATE_MODE_HEAT:
					if vin == common.EncryptedCfg.Vehicle.MxVin {
						SetSeatHeating(vin, seat, level.(int), true)
					} else {
						SetSeatHeating(vin, seat, level.(int), false)
					}
				case CLIMATE_MODE_COOL:
					SetSeatCooling(vin, seat+1, level.(int))
				}
			}
		}

		// set steering wheel heating
		if steeringWheelHeatingLevel != "" {
			if steeringWheelHeatingLevel == "auto" {
				SetSteeringWheelHeating(vin, true)
				SetSteeringWheelHeatingAuto(vin, true)
			} else {
				SetSteeringWheelHeating(vin, true)
				level, _ := strconv.Atoi(steeringWheelHeatingLevel)
				SetSteeringWheelHeatingLevel(vin, level)
			}
		}

		// create crontab to stop preconditioning at preferred time later in the day
		setupStopCron(vin, stopTime)
	}
}

// Extract climate configuration data out of Google Sheets.
func getClimatePreferences(climateConfig *sheets.ValueRange, dowIndex, startColIdx int64) map[string]any {
	var dTemp float64
	var pTemp float64
	var seatsClimateLevel []any
	var steeringWheelHeatingLevel string
	var stopTime time.Time

	dTemp, err := strconv.ParseFloat(climateConfig.Values[dowIndex][startColIdx].(string), 64)
	if err != nil {
		return nil
	}
	pTemp, _ = strconv.ParseFloat(climateConfig.Values[dowIndex][startColIdx+1].(string), 64)

	seatsClimateLevel = append(seatsClimateLevel, climateConfig.Values[dowIndex][startColIdx+2].(string))
	seatsClimateLevel = append(seatsClimateLevel, climateConfig.Values[dowIndex][startColIdx+3].(string))
	seatsClimateLevel = append(seatsClimateLevel, climateConfig.Values[dowIndex][startColIdx+4].(string))
	seatsClimateLevel = append(seatsClimateLevel, -1) // placeholder for index 3 as it's not assigned in the API
	seatsClimateLevel = append(seatsClimateLevel, climateConfig.Values[dowIndex][startColIdx+5].(string))
	seatsClimateLevel = append(seatsClimateLevel, climateConfig.Values[dowIndex][startColIdx+6].(string))

	steeringWheelHeatingLevel = climateConfig.Values[dowIndex][startColIdx+7].(string)

	stopTime = GetTodayTime(climateConfig.Values[dowIndex][startColIdx+9].(string))

	climatePreferences := map[string]any{
		"dTemp":                     dTemp,
		"pTemp":                     pTemp,
		"seatsClimateLevel":         seatsClimateLevel,
		"steeringWheelHeatingLevel": steeringWheelHeatingLevel,
		"stopTime":                  stopTime,
	}
	return climatePreferences
}

// Sends command to stop vehicle preconditioning based on a previously scheduled
// crontab configured in a Google Sheet.
func StopPreconditionCheck(vin string) {
	data := GetVehicleData(vin)

	if IsVehicleAtPrimary(data) {
		if data["response"].(map[string]any)["drive_state"].(map[string]any)["shift_state"] != nil {
			if data["response"].(map[string]any)["drive_state"].(map[string]any)["shift_state"].(string) != "D" &&
				data["response"].(map[string]any)["drive_state"].(map[string]any)["shift_state"].(string) != "R" &&
				data["response"].(map[string]any)["drive_state"].(map[string]any)["shift_state"].(string) != "N" { // only execute if the car is at primary location and in park
				StopPrecondition(vin)
			}
		} else {
			StopPrecondition(vin) // for some cars the shift_state is nil while in park
		}
	}
}

func setupStopCron(vin string, stop_time time.Time) {
	DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
		"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("stop", vin, "precondition")))
	CreateCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
		"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("stop", vin, "precondition")),
		stop_time.Minute(),
		stop_time.Hour(),
		stop_time.Day(),
		int(stop_time.Month()))
}

// List of data points to check for missing data in the vehicle response.
func getCheckListForClimate(data map[string]any) []any {
	response := GetSubMap(data, "response")
	driveState := GetSubMap(response, "drive_state")

	return []any{
		response["vin"],
		driveState["latitude"],
		driveState["longitude"],
		driveState["shift_state"],
	}
}
