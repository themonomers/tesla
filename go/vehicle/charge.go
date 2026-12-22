package vehicle

import (
	"bufio"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/themonomers/tesla/go/common"
)

var IsVehicleAtPrimary = common.IsVehicleAtPrimary
var IsVehicleAtSecondary = common.IsVehicleAtSecondary
var GetTomorrowTime = common.GetTomorrowTime
var SendWebhook = common.SendWebhook
var CreateCronTab = common.CreateCronTab
var DeleteCronTab = common.DeleteCronTab
var FindStringIn2DArray = common.FindStringIn2DArray
var GetGoogleSheetService = common.GetGoogleSheetService
var SendEmail = common.SendEmail
var GetInLineSub = common.GetInLineSub
var GetSubMap = common.GetSubMap

type Range struct {
	Start time.Time
	End   time.Time
}

var MX_FULL_CHARGE_RATE_AT_PRIMARY float64 = 25   // (mi/hr)
var M3_FULL_CHARGE_RATE_AT_PRIMARY float64 = 37   // (mi/hr)
var MX_FULL_CHARGE_RATE_AT_SECONDARY float64 = 20 // (mi/hr)
var M3_FULL_CHARGE_RATE_AT_SECONDARY float64 = 30 // (mi/hr)
var EARLIEST_CHARGING_START_TIME string = "00:00"
var CHARGING_STATE_COMPLETE = "Complete"
var CHARGING_STATE_CHARGING = "Charging"
var RECOMMENDED_TIRE_PRESSURE_M3 float64 = 42 // (psi)
var RECOMMENDED_TIRE_PRESSURE_MX float64 = 42 // (psi)

// Checks to see if the vehicles are plugged in, inferred from the charge
// port door status, and sends an email to notify if it's not.  Also sets
// scheduled charging time to start charging at the calculated date and time.
// Skips if it's not within 0.25 miles from the primary location.
//
// If one of the other cars is in the secondary location, set time charge
// start time based on the secondary charge rate and set the charge start
// time for the one at the primary location to charge at full charge rate.
func NotifyIsTeslaPluggedIn() {
	// get charging configuration info
	srv := GetGoogleSheetService()
	charge_config, err := srv.Spreadsheets.Values.Get(common.EncryptedCfg.Google.EvSpreadsheetId, "Charge!A3:C11").Do()
	if err != nil {
		slog.Warn("Retry getting configuration info from Google Sheets: " + err.Error())
		time.Sleep(WAIT_TIME * time.Second)
		NotifyIsTeslaPluggedIn()
	}

	// get climate configuration info
	climate_config, err := srv.Spreadsheets.Values.Get(common.EncryptedCfg.Google.EvSpreadsheetId, "Climate!A3:U22").Do()
	if err != nil {
		slog.Warn("Retry getting configuration info from Google Sheets: " + err.Error())
		time.Sleep(WAIT_TIME * time.Second)
		NotifyIsTeslaPluggedIn()
	}

	// get all vehicle data to avoid repeat API calls
	allVehicleData := getAllVehicleData([]string{common.EncryptedCfg.Vehicle.M3Vin, common.EncryptedCfg.Vehicle.MxVin})
	m3Data := allVehicleData[common.EncryptedCfg.Vehicle.M3Vin]
	mXData := allVehicleData[common.EncryptedCfg.Vehicle.MxVin]

	// send email notification if the car is not plugged in
	sendPluggedInMessage(m3Data,
		charge_config.Values[8][1].(string),
		common.EncryptedCfg.Notification.Email1,
		"")
	sendPluggedInMessage(mXData,
		charge_config.Values[8][2].(string),
		common.EncryptedCfg.Notification.Email2,
		common.EncryptedCfg.Notification.Email1)

	// set cars for scheduled charging by daily charge time preference
	day_of_week := time.Now().AddDate(0, 0, 1).Format("Monday")
	dow_index := FindStringIn2DArray(charge_config.Values, day_of_week)
	m3_target_finish_time := GetTomorrowTime(charge_config.Values[dow_index[0]][1].(string))
	mx_target_finish_time := GetTomorrowTime(charge_config.Values[dow_index[0]][2].(string))
	m3_charge_start_time := scheduleM3Charging(m3Data, mXData, m3_target_finish_time, mx_target_finish_time)
	mx_charge_start_time := scheduleMXCharging(m3Data, mXData, m3_target_finish_time, mx_target_finish_time)

	// set cabin preconditioning the next morning and check that it's not "skip"
	m3_climate_start_time := time.Time{}
	mx_climate_start_time := time.Time{}
	dow_index = FindStringIn2DArray(climate_config.Values, day_of_week)
	if climate_config.Values[dow_index[0]][9].(string) != "skip" {
		m3_climate_start_time = GetTomorrowTime(climate_config.Values[dow_index[0]][9].(string))
		m3_climate_start_time = SetPrecondition(m3Data, climate_config.Values[19][1].(string), m3_climate_start_time)
	}
	if climate_config.Values[dow_index[0]][19].(string) != "skip" {
		mx_climate_start_time := GetTomorrowTime(climate_config.Values[dow_index[0]][19].(string))
		mx_climate_start_time = SetPrecondition(mXData, climate_config.Values[19][11].(string), mx_climate_start_time)
	}

	// send email notification if either charging or preconditioning is scheduled
	sendScheduledChargeMessage(m3Data,
		m3_charge_start_time,
		m3_target_finish_time,
		m3_climate_start_time,
		common.EncryptedCfg.Notification.Email1,
		"")
	sendScheduledChargeMessage(mXData,
		mx_charge_start_time,
		mx_target_finish_time,
		mx_climate_start_time,
		common.EncryptedCfg.Notification.Email1,
		"")

	// check tire pressure and send webhook notification if low
	checkTirePressure(m3Data)
	checkTirePressure(mXData)
}

// Helper function to get the data for multiple vehicles and check for any
// missing data with retry.
func getAllVehicleData(vins []string) map[string]map[string]any {
	allVehicleData := make(map[string]map[string]any, len(vins))

	for _, vin := range vins {
		for {
			data := GetVehicleData(vin)

			if slices.Contains(getCheckListForCharge(data), nil) {
				slog.Warn(
					"Retry getAllVehicleData() returned nil for one or more elements",
					"vin", vin,
					"data", data,
				)
				time.Sleep(WAIT_TIME * time.Second)
				continue
			}

			allVehicleData[vin] = data
			break
		}
	}

	return allVehicleData
}

// List of data points to check for missing data in the vehicle response.
func getCheckListForCharge(data map[string]any) []any {
	response := GetSubMap(data, "response")
	chargeState := GetSubMap(response, "charge_state")
	driveState := GetSubMap(response, "drive_state")
	vehicleState := GetSubMap(response, "vehicle_state")
	vehicleConfig := GetSubMap(response, "vehicle_config")

	return []any{
		response["vin"],
		chargeState["battery_level"],
		chargeState["battery_range"],
		chargeState["charging_state"],
		chargeState["charge_limit_soc"],
		driveState["latitude"],
		driveState["longitude"],
		vehicleState["tpms_pressure_fl"],
		vehicleState["tpms_pressure_fr"],
		vehicleState["tpms_pressure_rl"],
		vehicleState["tpms_pressure_rr"],
		vehicleState["vehicle_name"],
		vehicleConfig["car_type"],
	}
}

// Modify car_type attribute to a string that is used in email messages.
func getCarType(data map[string]any) string {
	car := "model"
	carType := data["response"].(map[string]any)["vehicle_config"].(map[string]any)["car_type"].(string)

	// Trim "model" (case-insensitive) and format the remaining character(s)
	if suffix, ok := strings.CutPrefix(strings.ToLower(carType), car); ok && suffix != "" {
		return strings.ToUpper(car[:1]) + car[1:] + " " + strings.ToUpper(strings.TrimSpace(suffix))
	}

	return ""
}

// Schedule vehicle charging based on start time.  Assumes
// the crontab scheduled charging based on finish time has
// already run and preconditioning does not need to be set
// again.
func ChargeEarliest() {
	// get all vehicle data to avoid repeat API calls
	allVehicleData := getAllVehicleData([]string{common.EncryptedCfg.Vehicle.M3Vin, common.EncryptedCfg.Vehicle.MxVin})
	m3Data := allVehicleData[common.EncryptedCfg.Vehicle.M3Vin]
	mXData := allVehicleData[common.EncryptedCfg.Vehicle.MxVin]

	finish_times := calculateFinishTime(m3Data, mXData)
	m3_finish_time := finish_times["m3_finish_time"]
	mx_finish_time := finish_times["mx_finish_time"]

	fmt.Println("Charging at earliest off-peak time")
	fmt.Println("==================================")
	fmt.Println("Start time:  12:00 AM")
	fmt.Println("Model 3 estimated finish time:  " + m3_finish_time.Format("January 2, 2006 15:04"))
	fmt.Println("Model X estimated finish time:  " + mx_finish_time.Format("January 2, 2006 15:04"))

	reader := bufio.NewReader(os.Stdin)
	fmt.Println("\nDo you want to override scheduled departure to scheduled start at earliest off-peak time (y/N])?: ")
	confirm, _ := reader.ReadString('\n')
	confirm = strings.TrimSuffix(confirm, "\n")
	if confirm == "y" {
		// set cars for scheduled charging at the earliest off-peak time
		m3_start_time := scheduleEarliestCharging(m3Data)
		mx_start_time := scheduleEarliestCharging(mXData)

		fmt.Println("\nDo you want email confirmation (y/N])?: ")
		confirm, _ = reader.ReadString('\n')
		confirm = strings.TrimSuffix(confirm, "\n")
		if confirm == "y" {
			sendScheduledChargeMessage(m3Data,
				m3_start_time,
				m3_finish_time,
				time.Time{},
				common.EncryptedCfg.Notification.Email1,
				"")
			sendScheduledChargeMessage(mXData,
				mx_start_time,
				mx_finish_time,
				time.Time{},
				common.EncryptedCfg.Notification.Email1,
				"")
		} else {
			fmt.Println("No email confirmation")
		}
	} else {
		fmt.Println("Scheduled start canceled")
	}
}

func scheduleM3Charging(m3_data, mx_data map[string]any, m3_target_finish_time, mx_target_finish_time time.Time) time.Time {
	return scheduleCharging(m3_data, m3_data, mx_data, m3_target_finish_time, mx_target_finish_time)
}

func scheduleMXCharging(m3_data, mx_data map[string]any, m3_target_finish_time, mx_target_finish_time time.Time) time.Time {
	return scheduleCharging(mx_data, m3_data, mx_data, m3_target_finish_time, mx_target_finish_time)
}

// Called by a crontab to read vehicle range and expected charge
// finish time from a Google Sheet, then call the API to set a time
// for scheduled charging in the vehicle.
func scheduleCharging(data, m3_data, mx_data map[string]any, m3_target_finish_time, mx_target_finish_time time.Time) time.Time {
	var start_time time.Time

	if data["response"].(map[string]any)["charge_state"].(map[string]any)["charging_state"].(string) != CHARGING_STATE_COMPLETE {
		vin := data["response"].(map[string]any)["vin"].(string)
		isM3AtPrimary := IsVehicleAtPrimary(m3_data)
		isMxAtPrimary := IsVehicleAtPrimary(mx_data)
		scenario := ""

		// get calculated start time depending on location of cars
		switch vin {
		case common.EncryptedCfg.Vehicle.M3Vin:
			if isM3AtPrimary && isMxAtPrimary {
				scenario = "m3_primary_shared_rate"
			} else if isM3AtPrimary && !isMxAtPrimary {
				scenario = "m3_primary_full_rate"
			} else if IsVehicleAtSecondary(m3_data) {
				scenario = "m3_secondary_full_rate"
			}
		case common.EncryptedCfg.Vehicle.MxVin:
			if isMxAtPrimary && isM3AtPrimary {
				scenario = "mx_primary_shared_rate"
			} else if isMxAtPrimary && !isM3AtPrimary {
				scenario = "mx_primary_full_rate"
			} else if IsVehicleAtSecondary(mx_data) {
				scenario = "mx_secondary_full_rate"
			}
		}

		if scenario == "" {
			return time.Time{}
		}

		start_time = calculateScheduledCharging(scenario,
			m3_data,
			mx_data,
			m3_target_finish_time,
			mx_target_finish_time)

		total_minutes := (start_time.Hour() * 60) + start_time.Minute()

		// Remove any previous charge schedule by this program, id=1
		RemoveChargeSchedule(vin, 1)
		AddChargeSchedule(vin,
			data["response"].(map[string]any)["drive_state"].(map[string]any)["latitude"].(float64),
			data["response"].(map[string]any)["drive_state"].(map[string]any)["longitude"].(float64),
			total_minutes,
			1)
		StopCharge(vin) // for some reason charging starts sometimes after scheduled charging API is called

		scheduleBackupCharging(data, start_time.Add(10*time.Minute))

		return start_time
	} else {
		return time.Time{}
	}
}

// Schedule charging based on earliest time for off-peak rates.
func scheduleEarliestCharging(data map[string]any) time.Time {
	var start_time time.Time

	vin := data["response"].(map[string]any)["vin"].(string)

	if data["response"].(map[string]any)["charge_state"].(map[string]any)["charging_state"].(string) != CHARGING_STATE_COMPLETE &&
		IsVehicleAtPrimary(data) {
		start_time = GetTomorrowTime(EARLIEST_CHARGING_START_TIME)
		total_minutes := (start_time.Hour() * 60) + start_time.Minute()

		// Remove any previous scheduled charging by this program, temporarily set to
		// id=1, until I can figure out how to view the list of charge schedules and
		// their corresponding ID's.
		RemoveChargeSchedule(vin, 1)
		AddChargeSchedule(vin,
			data["response"].(map[string]any)["drive_state"].(map[string]any)["latitude"].(float64),
			data["response"].(map[string]any)["drive_state"].(map[string]any)["longitude"].(float64),
			total_minutes,
			1)
		StopCharge(vin) // for some reason charging starts sometimes after scheduled charging API is called

		scheduleBackupCharging(data, start_time.Add(10*time.Minute))

		return start_time
	} else {
		return time.Time{}
	}
}

// Additional scheduled charging check run on crontab.  If it failed to start, this
// will attempt to start it at the target time.
func CheckCharge(vin string) {
	data := GetVehicleData(vin)

	if IsVehicleAtPrimary(data) &&
		data["response"].(map[string]any)["charge_state"].(map[string]any)["charging_state"].(string) != CHARGING_STATE_CHARGING &&
		(data["response"].(map[string]any)["charge_state"].(map[string]any)["charging_state"].(string) != CHARGING_STATE_COMPLETE ||
			data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_level"].(float64) <=
				data["response"].(map[string]any)["charge_state"].(map[string]any)["charge_limit_soc"].(float64)) {
		slog.Warn("checkCharge(" + vin + "): Scheduled charging failed to start.  Starting backup charging.")
		StartCharge(vin)
	}
}

// Create a crontab to check if scheduled charging has started.
func scheduleBackupCharging(data map[string]any, start_time time.Time) {
	vin := data["response"].(map[string]any)["vin"].(string)

	if IsVehicleAtPrimary(data) {
		// create backup charging start crontab at target time tomorrow
		DeleteCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
			"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("check", vin, "charge")))
		CreateCronTab(fmt.Sprintf("cd /home/pi/tesla/go && /usr/bin/timeout -k 60 300 go run main.go -%s >> "+
			"/home/pi/tesla/go/cron.log 2>&1", GetInLineSub("check", vin, "charge")),
			start_time.Minute(),
			start_time.Hour(),
			start_time.Day(),
			int(start_time.Month()))
	}
}

// Calculates the scheduled charging time for 2 vehicles depending
// on their location, charge state, and finish time.
func calculateScheduledCharging(scenario string, m3_data map[string]any, mx_data map[string]any, m3_target_finish_time time.Time, mx_target_finish_time time.Time) time.Time {
	var m3_start_time time.Time
	var mx_start_time time.Time

	miles_needed := calculateMilesNeeded(m3_data, mx_data)
	mx_miles_needed := miles_needed["mx_miles_needed"]
	m3_miles_needed := miles_needed["m3_miles_needed"]

	// Calculate scheduled charging time based on location of cars
	switch scenario {
	case "mx_primary_shared_rate", "m3_primary_shared_rate":
		mx_charging_time_at_full_rate := mx_miles_needed / MX_FULL_CHARGE_RATE_AT_PRIMARY // hours
		m3_charging_time_at_full_rate := m3_miles_needed / M3_FULL_CHARGE_RATE_AT_PRIMARY // hours

		mx_start_time_at_full_rate := mx_target_finish_time.Add(time.Duration(-mx_charging_time_at_full_rate * float64(time.Hour)))
		m3_start_time_at_full_rate := m3_target_finish_time.Add(time.Duration(-m3_charging_time_at_full_rate * float64(time.Hour)))

		// Determine if there is a charging time overlap
		overlap := getRangeOverlap(mx_start_time_at_full_rate, mx_target_finish_time, m3_start_time_at_full_rate, m3_target_finish_time)

		// 1.  Charging times don't overlap
		//
		//                                     Charging at full rate   | 10:00
		// Car 1                           |===========================|
		// Car 2 |======================|
		//        Charging at full rate | 7:00
		if overlap <= 0 {
			if scenario == "m3_primary_shared_rate" {
				return m3_start_time_at_full_rate
			}

			if scenario == "mx_primary_shared_rate" {
				return mx_start_time_at_full_rate
			}
		} else {
			// 2a.  Charging times overlap, fully with different finish times
			//
			//       Charging at
			//       full rate                        Charging at full rate | 10:00
			// Car 1 |============|==============|==========================|
			// Car 2              |==============|
			//             Charging at half rate | 7:00
			if !mx_target_finish_time.Equal(m3_target_finish_time) &&
				((mx_start_time_at_full_rate.Before(m3_start_time_at_full_rate) && mx_target_finish_time.After(m3_target_finish_time)) ||
					(m3_start_time_at_full_rate.Before(mx_start_time_at_full_rate) && m3_target_finish_time.After(mx_target_finish_time))) {
				// Find the longer session
				if mx_target_finish_time.Sub(mx_start_time_at_full_rate).Seconds() > m3_target_finish_time.Sub(m3_start_time_at_full_rate).Seconds() {
					// Car 2
					m3_charging_time_at_half_rate := m3_miles_needed / (M3_FULL_CHARGE_RATE_AT_PRIMARY / 2)
					m3_start_time = m3_target_finish_time.Add(time.Duration(-m3_charging_time_at_half_rate * float64(time.Hour)))

					// Car 1
					mx_miles_added_at_full_rate := mx_target_finish_time.Sub(m3_target_finish_time).Seconds() / 60 / 60 * MX_FULL_CHARGE_RATE_AT_PRIMARY
					mx_miles_added_at_half_rate := m3_charging_time_at_half_rate * (MX_FULL_CHARGE_RATE_AT_PRIMARY / 2)
					mx_miles_remaining := mx_miles_needed - mx_miles_added_at_full_rate - mx_miles_added_at_half_rate
					mx_start_time = mx_target_finish_time.Add(time.Duration(-mx_miles_added_at_full_rate / MX_FULL_CHARGE_RATE_AT_PRIMARY * float64(time.Hour)))
					mx_start_time = mx_start_time.Add(time.Duration(-mx_miles_added_at_half_rate / (MX_FULL_CHARGE_RATE_AT_PRIMARY / 2) * float64(time.Hour)))
					mx_start_time = mx_start_time.Add(time.Duration(-mx_miles_remaining / MX_FULL_CHARGE_RATE_AT_PRIMARY * float64(time.Hour)))

				} else {
					// Car 2
					mx_charging_time_at_half_rate := mx_miles_needed / (MX_FULL_CHARGE_RATE_AT_PRIMARY / 2)
					mx_start_time = mx_target_finish_time.Add(time.Duration(-mx_charging_time_at_half_rate * float64(time.Hour)))

					// Car 1
					m3_miles_added_at_full_rate := m3_target_finish_time.Sub(mx_target_finish_time).Seconds() / 60 / 60 * M3_FULL_CHARGE_RATE_AT_PRIMARY
					m3_miles_added_at_half_rate := mx_charging_time_at_half_rate * (M3_FULL_CHARGE_RATE_AT_PRIMARY / 2)
					m3_miles_remaining := m3_miles_needed - m3_miles_added_at_full_rate - m3_miles_added_at_half_rate
					m3_start_time = m3_target_finish_time.Add(time.Duration(-m3_miles_added_at_full_rate / M3_FULL_CHARGE_RATE_AT_PRIMARY * float64(time.Hour)))
					m3_start_time = m3_start_time.Add(time.Duration(-m3_miles_added_at_half_rate / (M3_FULL_CHARGE_RATE_AT_PRIMARY / 2) * float64(time.Hour)))
					m3_start_time = m3_start_time.Add(time.Duration(-m3_miles_remaining / M3_FULL_CHARGE_RATE_AT_PRIMARY * float64(time.Hour)))
				}
				// 2b.  Charging times overlap, partially
				//
				//                                        Charging at full rate | 10:00
				// Car 1                      |=======|=========================|
				// Car 2 |====================|=======|
				//        Charging at full            | 7:00
				//        rate                Charging at
				//                            half rate
			} else if mx_target_finish_time.After(m3_target_finish_time) {
				// Car 1
				mx_miles_added_at_full_rate := mx_target_finish_time.Sub(m3_target_finish_time).Seconds() /
					60 /
					60 *
					MX_FULL_CHARGE_RATE_AT_PRIMARY
				mx_miles_remaining := mx_miles_needed - mx_miles_added_at_full_rate
				mx_charging_time_at_half_rate := mx_miles_remaining / (MX_FULL_CHARGE_RATE_AT_PRIMARY / 2) // hours
				mx_start_time := m3_target_finish_time.Add(time.Duration(-mx_charging_time_at_half_rate * float64(time.Hour)))

				// Car 2
				m3_miles_added_at_half_rate := m3_target_finish_time.Sub(mx_start_time).Seconds() /
					60 /
					60 *
					(M3_FULL_CHARGE_RATE_AT_PRIMARY / 2)
				m3_miles_remaining := m3_miles_needed - m3_miles_added_at_half_rate
				m3_charging_time_at_full_rate = m3_miles_remaining / M3_FULL_CHARGE_RATE_AT_PRIMARY // hours
				m3_start_time = mx_start_time.Add(time.Duration(-m3_charging_time_at_full_rate * float64(time.Hour)))
			} else if mx_target_finish_time.Before(m3_target_finish_time) {
				// Car 1
				m3_miles_added_at_full_rate := m3_target_finish_time.Sub(mx_target_finish_time).Seconds() /
					60 /
					60 *
					M3_FULL_CHARGE_RATE_AT_PRIMARY
				m3_miles_remaining := m3_miles_needed - m3_miles_added_at_full_rate
				m3_charging_time_at_half_rate := m3_miles_remaining / (M3_FULL_CHARGE_RATE_AT_PRIMARY / 2) // hours
				m3_start_time = mx_target_finish_time.Add(time.Duration(-m3_charging_time_at_half_rate * float64(time.Hour)))

				// Car 2
				mx_miles_added_at_half_rate := mx_target_finish_time.Sub(m3_start_time).Seconds() /
					60 /
					60 *
					(MX_FULL_CHARGE_RATE_AT_PRIMARY / 2)
				mx_miles_remaining := mx_miles_needed - mx_miles_added_at_half_rate
				mx_charging_time_at_full_rate = mx_miles_remaining / MX_FULL_CHARGE_RATE_AT_PRIMARY // hours
				mx_start_time = m3_start_time.Add(time.Duration(-mx_charging_time_at_full_rate * float64(time.Hour)))

				// 2c.  Charging times overlap, fully with the same finish times
				//
				// For the longer/earlier start time, calculate the start time based on a part of
				// the charging session being at half rate and another part at full rate.  The session
				// will charge at half rate when the other car begins charging but the difference in
				// miles/charge that starts before the other car will be at full rate.
				//
				//                                  Charging at half rate   | 07:00
				// Car 1                        |===========================|
				// Car 2 |======================|===========================|
				//        Charging at full rate
			} else if mx_target_finish_time.Equal(m3_target_finish_time) {
				mx_charging_time_at_half_rate := mx_miles_needed / (MX_FULL_CHARGE_RATE_AT_PRIMARY / 2) // hours
				m3_charging_time_at_half_rate := m3_miles_needed / (M3_FULL_CHARGE_RATE_AT_PRIMARY / 2) // hours

				mx_start_time_at_half_rate := mx_target_finish_time.Add(time.Duration(-mx_charging_time_at_half_rate * float64(time.Hour)))
				m3_start_time_at_half_rate := m3_target_finish_time.Add(time.Duration(-m3_charging_time_at_half_rate * float64(time.Hour)))

				if mx_start_time_at_half_rate.Before(m3_start_time_at_half_rate) {
					// Car 1 (The shorter/later start time will charge at half rate the entire session)
					m3_start_time = m3_start_time_at_half_rate

					// Car 2
					mx_miles_added_at_half_rate := mx_target_finish_time.Sub(m3_start_time_at_half_rate).Seconds() /
						60 /
						60 *
						(MX_FULL_CHARGE_RATE_AT_PRIMARY / 2)
					mx_miles_remaining := mx_miles_needed - mx_miles_added_at_half_rate
					mx_miles_remaining_charging_time_at_full_rate := mx_miles_remaining / MX_FULL_CHARGE_RATE_AT_PRIMARY
					mx_start_time = m3_start_time_at_half_rate.Add(time.Duration(-mx_miles_remaining_charging_time_at_full_rate * float64(time.Hour)))
				} else {
					// Car 1 (The shorter/later start time will charge at half rate the entire session)
					mx_start_time = mx_start_time_at_half_rate

					// Car 2
					m3_miles_added_at_half_rate := m3_target_finish_time.Sub(mx_start_time_at_half_rate).Seconds() /
						60 /
						60 *
						(M3_FULL_CHARGE_RATE_AT_PRIMARY / 2)
					m3_miles_remaining := m3_miles_needed - m3_miles_added_at_half_rate
					m3_miles_remaining_charging_time_at_full_rate := m3_miles_remaining / M3_FULL_CHARGE_RATE_AT_PRIMARY
					m3_start_time = mx_start_time_at_half_rate.Add(time.Duration(-m3_miles_remaining_charging_time_at_full_rate * float64(time.Hour)))
				}
			}

			if scenario == "m3_primary_shared_rate" {
				return m3_start_time
			}

			if scenario == "mx_primary_shared_rate" {
				return mx_start_time
			}
		}
	case "mx_primary_full_rate":
		mx_start_time = mx_target_finish_time.Add(time.Duration(-mx_miles_needed / MX_FULL_CHARGE_RATE_AT_PRIMARY * float64(time.Hour)))

		return mx_start_time
	case "m3_primary_full_rate":
		m3_start_time = m3_target_finish_time.Add(time.Duration(-m3_miles_needed / M3_FULL_CHARGE_RATE_AT_PRIMARY * float64(time.Hour)))

		return m3_start_time
	case "mx_secondary_full_rate":
		mx_start_time = mx_target_finish_time.Add(time.Duration(-mx_miles_needed / MX_FULL_CHARGE_RATE_AT_SECONDARY * float64(time.Hour)))

		return mx_start_time
	case "m3_secondary_full_rate":
		m3_start_time = m3_target_finish_time.Add(time.Duration(-m3_miles_needed / M3_FULL_CHARGE_RATE_AT_SECONDARY * float64(time.Hour)))

		return m3_start_time
	}

	return time.Now()
}

// Helper function to determine how many seconds 2 ranges of times overlap.
func getRangeOverlap(mx_start_time_at_full_rate, mx_target_finish_time, m3_start_time_at_full_rate, m3_target_finish_time time.Time) float64 {
	r1 := Range{Start: mx_start_time_at_full_rate, End: mx_target_finish_time}
	r2 := Range{Start: m3_start_time_at_full_rate, End: m3_target_finish_time}

	latest_start := latestTime(r1.Start, r2.Start)
	earliest_end := earliestTime(r1.End, r2.End)

	// Handle potential negative duration (overlapping ranges or incorrect calculations)
	delta := earliest_end.Sub(latest_start)
	if delta < 0 {
		delta = 0 // Set overlap to 0 if duration is negative
	}

	return math.Max(0, delta.Seconds())
}

func latestTime(t1, t2 time.Time) time.Time {
	if t1.After(t2) {
		return t1
	}
	return t2
}

func earliestTime(t1, t2 time.Time) time.Time {
	if t1.Before(t2) {
		return t1
	}
	return t2
}

// Calculates the finish time based on earlist off-peak start time.
func calculateFinishTime(m3_data, mx_data map[string]any) map[string]time.Time {
	miles_needed := calculateMilesNeeded(m3_data, mx_data)

	// Calculate how long charging will take based on miles needed
	mx_charging_time_at_full_rate := miles_needed["mx_miles_needed"] / MX_FULL_CHARGE_RATE_AT_PRIMARY
	m3_charging_time_at_full_rate := miles_needed["m3_miles_needed"] / M3_FULL_CHARGE_RATE_AT_PRIMARY

	leftover_time := 0.00
	mx_charging_time := 0.00
	m3_charging_time := 0.00

	if mx_charging_time_at_full_rate > m3_charging_time_at_full_rate {
		leftover_time = mx_charging_time_at_full_rate - m3_charging_time_at_full_rate

		mx_charging_time = (m3_charging_time_at_full_rate * 2) + leftover_time
		m3_charging_time = m3_charging_time_at_full_rate * 2
	} else if mx_charging_time_at_full_rate < m3_charging_time_at_full_rate {
		leftover_time = m3_charging_time_at_full_rate - mx_charging_time_at_full_rate

		mx_charging_time = mx_charging_time_at_full_rate * 2
		m3_charging_time = (mx_charging_time_at_full_rate * 2) + leftover_time
	}

	mx_finish_time := GetTomorrowTime(EARLIEST_CHARGING_START_TIME).Add(time.Duration(mx_charging_time * float64(time.Hour)))
	m3_finish_time := GetTomorrowTime(EARLIEST_CHARGING_START_TIME).Add(time.Duration(m3_charging_time * float64(time.Hour)))

	finish_times := map[string]time.Time{"mx_finish_time": mx_finish_time, "m3_finish_time": m3_finish_time}
	return finish_times
}

// Calculate how many miles are needed for charging based on
// current range and charging % target
func calculateMilesNeeded(m3_data, mx_data map[string]any) map[string]float64 {
	mx_current_range := mx_data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64)
	m3_current_range := m3_data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64)

	mx_max_range := (mx_data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64) /
		(mx_data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_level"].(float64) / 100.0))
	m3_max_range := (m3_data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64) /
		(m3_data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_level"].(float64) / 100.0))

	mx_charge_limit := mx_data["response"].(map[string]any)["charge_state"].(map[string]any)["charge_limit_soc"].(float64) / 100.0
	m3_charge_limit := m3_data["response"].(map[string]any)["charge_state"].(map[string]any)["charge_limit_soc"].(float64) / 100.0

	mx_target_range := mx_max_range * mx_charge_limit
	m3_target_range := m3_max_range * m3_charge_limit

	mx_miles_needed := 0.00
	if (mx_target_range - mx_current_range) > 0 {
		mx_miles_needed = mx_target_range - mx_current_range
	}
	m3_miles_needed := 0.00
	if (m3_target_range - m3_current_range) > 0 {
		m3_miles_needed = m3_target_range - m3_current_range
	}

	miles_needed := map[string]float64{"mx_miles_needed": mx_miles_needed, "m3_miles_needed": m3_miles_needed}
	return miles_needed
}

// Email message to notify if a car is not plugged in with range info.
func sendPluggedInMessage(data map[string]any, notify, to, cc string) {
	// check if email notification is set to "on" and send an email if the
	// vehicle is not plugged in
	if notify == "on" &&
		data["response"].(map[string]any)["charge_state"].(map[string]any)["charging_state"].(string) == "Disconnected" {

		battery_level := data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_level"].(float64)
		battery_range := data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64)
		vehicle := getCarType(data)

		message := "Your car is not plugged in.  \n\nCurrent battery level is " +
			strconv.FormatFloat(battery_level, 'f', -1, 64) +
			"%, " +
			strconv.FormatFloat(battery_range, 'f', -1, 64) +
			" estimated miles.  \n\n-Your " + vehicle
		SendEmail(to,
			"Please Plug In Your "+vehicle,
			message,
			cc)
	}
}

// Email message to notify when a car is scheduled for charging and/or preconditioning with range info.
func sendScheduledChargeMessage(data map[string]any, charge_start_time, finish_time, climate_start_time time.Time, to, cc string) {
	var message string
	var subject string
	vehicle := getCarType(data)

	if !charge_start_time.IsZero() {
		message = "The " + vehicle + " is set to charge at " +
			charge_start_time.Format("January 2, 2006 15:04") +
			" to " +
			strconv.FormatFloat(data["response"].(map[string]any)["charge_state"].(map[string]any)["charge_limit_soc"].(float64), 'f', -1, 64) + "%" +
			" by " + finish_time.Format("15:04") + ", " +
			strconv.FormatFloat((data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64)/
				data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_level"].(float64)*
				data["response"].(map[string]any)["charge_state"].(map[string]any)["charge_limit_soc"].(float64)), 'f', 0, 64) + " miles of estimated range.  " +
			"The " + vehicle + " is currently at " +
			strconv.FormatFloat(data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_level"].(float64), 'f', 0, 64) + "%, " +
			strconv.FormatFloat(data["response"].(map[string]any)["charge_state"].(map[string]any)["battery_range"].(float64), 'f', 0, 64) + " miles of estimated range.\n\n"
	}

	if !climate_start_time.IsZero() {
		message += "Preconditioning is set to start at " + climate_start_time.Format("January 2, 2006 15:04") + "."
	}

	if !charge_start_time.IsZero() || !climate_start_time.IsZero() {
		if !charge_start_time.IsZero() && !climate_start_time.IsZero() {
			subject = vehicle + " Set to Charge and Precondition"
		} else if !charge_start_time.IsZero() && climate_start_time.IsZero() {
			subject = vehicle + " Set to Charge"
		} else if charge_start_time.IsZero() && !climate_start_time.IsZero() {
			subject = vehicle + " Set to Precondition"
		}

		SendEmail(to,
			subject,
			message,
			cc)
	}
}

// Send webhook notification if any tire is below the recommended pressure.
func checkTirePressure(data map[string]any) {
	var recommended_tire_pressure float64 = 0
	switch data["response"].(map[string]any)["vin"].(string) {
	case common.EncryptedCfg.Vehicle.M3Vin:
		recommended_tire_pressure = RECOMMENDED_TIRE_PRESSURE_M3
	case common.EncryptedCfg.Vehicle.MxVin:
		recommended_tire_pressure = RECOMMENDED_TIRE_PRESSURE_MX
	}

	fl_tp := common.BarToPsi(data["response"].(map[string]any)["vehicle_state"].(map[string]any)["tpms_pressure_fl"].(float64))
	fr_tp := common.BarToPsi(data["response"].(map[string]any)["vehicle_state"].(map[string]any)["tpms_pressure_fr"].(float64))
	rl_tp := common.BarToPsi(data["response"].(map[string]any)["vehicle_state"].(map[string]any)["tpms_pressure_rl"].(float64))
	rr_tp := common.BarToPsi(data["response"].(map[string]any)["vehicle_state"].(map[string]any)["tpms_pressure_rr"].(float64))

	if fl_tp < recommended_tire_pressure ||
		fr_tp < recommended_tire_pressure ||
		rl_tp < recommended_tire_pressure ||
		rr_tp < recommended_tire_pressure {
		SendWebhook("Vehicle Alerts",
			data["response"].(map[string]any)["vehicle_state"].(map[string]any)["vehicle_name"].(string)+
				" tire pressure is low:  \n"+
				"  Front Left:  "+strconv.FormatFloat(fl_tp, 'f', 1, 64)+" psi\n"+
				"  Front Right: "+strconv.FormatFloat(fr_tp, 'f', 1, 64)+" psi\n"+
				"  Rear Left:   "+strconv.FormatFloat(rl_tp, 'f', 1, 64)+" psi\n"+
				"  Rear Right:  "+strconv.FormatFloat(rr_tp, 'f', 1, 64)+" psi\n\n"+
				"Please check and inflate to "+strconv.FormatFloat(recommended_tire_pressure, 'f', 0, 64)+" psi.")
	}
}
