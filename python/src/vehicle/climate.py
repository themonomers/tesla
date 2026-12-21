import time
import argparse
import vehicle.api as api

from vehicle.api import (
  get_vehicle_data, 
  set_temp, 
  set_seat_heating, 
  set_seat_cooling,
  set_seat_climate_auto,
  set_steering_wheel_heating,
  set_steering_wheel_heating_level,
  set_steering_wheel_heating_auto
)
from common.googleutil import get_google_sheet_service
from common.utilities import (
  is_vehicle_at_primary, 
  get_today_time, 
  get_current_weather,
  delete_cron,
  create_cron
)
from common.argutil import CustomHelpFormatter
from common.logutil import log
from common.configutil import config
from common.constants import (
  M3_VIN,
  MX_VIN,
  EV_SPREADSHEET_ID,
  PRIMARY_LAT,
  PRIMARY_LNG,
  WAIT_TIME,
  CLIMATE_PRECONDITION_DAY_SKIP
)
from datetime import datetime

CLIMATE_ECO_MODE_OFF = 'off'
CLIMATE_MODE_HEAT = 'heat'
CLIMATE_MODE_COOL = 'cool'


##
# Creates a trigger to precondition the cabin for the following morning, 
# based on if the car is at the primary location and if "Eco Mode" is off 
# similar to how Nest thermostats work for vacation scenarios.  With the 
# new endpoints released, you can achieve the same functionality by setting 
# scheduled departure for preconditioning.  I decided to keep this code 
# running as I don't drive long distances so the added feature of 
# preconditioning the battery, in addition to the cabin, is a waste of 
# energy (entropy) for me.
#
# author: mjhwa@yahoo.com
## 
def set_precondition(data, eco_mode, start_time):
  vin = data['response']['vin']

  # check if eco mode is off first so we don't have to even call the 
  # Tesla API if we don't have to
  if eco_mode == CLIMATE_ECO_MODE_OFF:
    # check if the car is with 0.25 miles of the primary location
    if is_vehicle_at_primary(data):
      # create precondition start crontab at preferred time tomorrow
      delete_cron(f'{config["cron"]["climate_start"]}{"m3" if vin == M3_VIN else "mx"} {config["cron"]["redirect"]}')
      create_cron(
        f'{config["cron"]["climate_start"]}{"m3" if vin == M3_VIN else "mx"} {config["cron"]["redirect"]}',
        start_time.month,
        start_time.day,
        start_time.hour,
        start_time.minute
      )

      return start_time
  return None


def start_m3_precondition():
  start_precondition(M3_VIN, 1)


def start_mx_precondition():
  start_precondition(MX_VIN, 11)


##
# Checks a Google Sheet for heating and cooling preferences and sends a command 
# to precondition the car.  Includes seat heating preferences. Originally this 
# just used the inside car temp but to also account for the outside temperature, 
# it might be more comfortable for the occupants to look at the average of the 
# two to determine when to pre-heat/cool.
#
# Uses a weather API instead of the inside or outside temp data from the cars.  
# The temp data from the cars don't seem to be accurate enough and not 
# representative of passenger comfort of when to pre-heat/cool.
#
# author: mjhwa@yahoo.com
##
def start_precondition(vin, start_col_idx):
  try:
    # get configuration info
    service = get_google_sheet_service()
    climate_config = service.spreadsheets().values().get(
      spreadsheetId=EV_SPREADSHEET_ID, 
      range='Climate!A3:U22'
    ).execute().get('values', [])
    service.close()

    # check if eco mode is off first so we don't have to even call the Tesla API if we don't have to
    if climate_config[19][start_col_idx] != CLIMATE_ECO_MODE_OFF: return

    # get today's day of week to compare against Google Sheet climate preferences for that day
    day_of_week = datetime.today().strftime('%A')
    dow_index = [index for index, element in enumerate(climate_config) if day_of_week in element]

    # get local weather
    wdata = get_current_weather(PRIMARY_LAT, PRIMARY_LNG)
    log().debug('temp: %s', wdata['current']['temp'])
    log().debug('cold temp threshold: %s', climate_config[17][start_col_idx])
    log().debug('hot temp threshold: %s', climate_config[18][start_col_idx])

    # compare temp readings and threshold to determine heating or cooling temps to use
    mode = ''
    if wdata['current']['temp'] < float(climate_config[17][start_col_idx]):
      # check if the specific day is marked as "skip"
      if climate_config[dow_index[0]][start_col_idx + 8] == CLIMATE_PRECONDITION_DAY_SKIP: return

      # get pre-heat preferences  
      climate_preferences = get_climate_preferences(climate_config, dow_index[0], start_col_idx)

      mode = CLIMATE_MODE_HEAT
    elif wdata['current']['temp'] > float(climate_config[18][start_col_idx]):
      if climate_config[dow_index[1]][start_col_idx + 8] == CLIMATE_PRECONDITION_DAY_SKIP: return

      # get pre-cool preferences
      climate_preferences = get_climate_preferences(climate_config, dow_index[1], start_col_idx)

      mode = CLIMATE_MODE_COOL
    else:
      return # outside temp is within cold and hot thresholds so no preconditioning required; inside and outside car temp readings seem to be inaccurate until the HVAC runs

    d_temp = climate_preferences['d_temp']
    p_temp = climate_preferences['p_temp']
    seats_climate_level = climate_preferences['seats_climate_level']
    steering_wheel_heating_level = climate_preferences['steering_wheel_heating_level']
    stop_time = climate_preferences['stop_time']
    log().debug('d_temp: %s', d_temp)
    log().debug('p_temp: %s', p_temp)
    log().debug('seats_climate_level: %s', seats_climate_level)
    log().debug('steering_wheel_heating_level: %s', steering_wheel_heating_level)
    log().debug('stop_time: %s', stop_time)

    # no need to execute if the car is not at primary location
    while True:
      data = get_vehicle_data(vin)

      if any(x is None for x in get_check_list(data)):
        log().warning('Retry start_precondition(), get_vehicle_data(%s) '
                      'returned None for one or more elements: %s', vin, data)
        time.sleep(WAIT_TIME)
        continue

      break

    if is_vehicle_at_primary(data):
      # send command to start auto conditioning
      api.start_precondition(vin)

      # set driver and passenger temps
      set_temp(vin, d_temp, p_temp)
      
      # set seat heating or cooling
      for seat, level in enumerate(seats_climate_level):
        if seat == 3 or not level:
          continue # skip seat 3 as it's not used in the Google Sheet and skip any blank cells

        if level == 'auto':
          set_seat_climate_auto(vin, True, int(seat + 1))
        else:
          if mode == CLIMATE_MODE_HEAT and vin == M3_VIN:
            set_seat_heating(vin, int(seat), int(level))
          elif mode == CLIMATE_MODE_HEAT and vin == MX_VIN:
            set_seat_heating(vin, int(seat), int(level), True)
          elif mode == CLIMATE_MODE_COOL:
            set_seat_cooling(vin, int(seat + 1), int(level))

      # set steering wheel heating 
      if steering_wheel_heating_level:
        if steering_wheel_heating_level == 'auto':
          set_steering_wheel_heating(vin, True)
          set_steering_wheel_heating_auto(vin, True)
        else:
          set_steering_wheel_heating(vin, True)
          set_steering_wheel_heating_level(vin, steering_wheel_heating_level)

      # create crontab to stop preconditioning at preferred time later in the day
      setup_stop_cron(vin, stop_time)
  except Exception as e:
    log().error('start_precondition(%s): %s', vin, e, exc_info=True)


##
# Extract climate configuration data out of Google Sheets.
#
# author: mjhwa@yahoo.com
##
def get_climate_preferences(climate_config, dow_index, start_col_idx):
  d_temp = 0
  p_temp = 0
  seats_climate_level = []
  steering_wheel_heating_level = ''
  stop_time = ''

  try:
    d_temp = float(climate_config[dow_index][start_col_idx])
    p_temp = float(climate_config[dow_index][start_col_idx + 1])
  except ValueError:
    return

  seats_climate_level.append(climate_config[dow_index][start_col_idx + 2])
  seats_climate_level.append(climate_config[dow_index][start_col_idx + 3])
  seats_climate_level.append(climate_config[dow_index][start_col_idx + 4])
  seats_climate_level.append(-1) # placeholder for index 3 as it's not used in the Google Sheet
  seats_climate_level.append(climate_config[dow_index][start_col_idx + 5])
  seats_climate_level.append(climate_config[dow_index][start_col_idx + 6])

  steering_wheel_heating_level = climate_config[dow_index][start_col_idx + 7]

  stop_time = get_today_time(climate_config[dow_index][start_col_idx + 9])  

  climate_preferences = {
    'd_temp': d_temp,
    'p_temp': p_temp,
    'seats_climate_level': seats_climate_level,
    'steering_wheel_heating_level': steering_wheel_heating_level,
    'stop_time': stop_time
  }

  return climate_preferences


def setup_stop_cron(vin, stop_time):
  delete_cron(f'{config["cron"]["climate_stop"]}{"m3" if vin == M3_VIN else "mx"} {config["cron"]["redirect"]}')
  create_cron(
    f'{config["cron"]["climate_stop"]}{"m3" if vin == M3_VIN else "mx"} {config["cron"]["redirect"]}',
    stop_time.month,
    stop_time.day,
    stop_time.hour,
    stop_time.minute
  )


##
# Sends command to stop vehicle preconditioning based on a previously scheduled
# crontab configured in a Google Sheet.
#
# author: mjhwa@yahoo.com
##
def stop_precondition(vin):
  try:
    while True:
      data = get_vehicle_data(vin)

      if any(x is None for x in get_check_list(data)):
        log().warning('Retry stop_precondition(), get_vehicle_data(%s) '
                      'returned None for one or more elements: %s', vin, data)
        time.sleep(WAIT_TIME)
        continue

      break

    if (
      is_vehicle_at_primary(data)
      and data['response']['drive_state']['shift_state'] not in {'D', 'R', 'N'}
    ): # only execute if the car is at primary location and in park
      api.stop_precondition(vin)
  except Exception as e:
    log().error('stop_precondition(%s): %s', vin, e, exc_info=True)


##
# List of data points to check for missing data in the vehicle response. 
#
# author: mjhwa@yahoo.com
##
def get_check_list(data):
  response = (data or {}).get('response') or {}
  drive_state = response.get('drive_state') or {}

  return [
    response.get('vin'),
    drive_state.get('latitude'),
    drive_state.get('longitude'),
    drive_state.get('shift_state'),
  ]


def main(parser):
  args = parser.parse_args()

  if args.start:
    if args.start[0] == 'm3':
      start_m3_precondition()
    elif args.start[0] == 'mx':
      start_mx_precondition()
    else:
      parser.error('invalid VEHICLE type, must be \'m3\' or \'mx\'')
  elif args.stop:
    if args.stop[0] == 'm3':
      stop_precondition(M3_VIN)
    elif args.stop[0] == 'mx':
      stop_precondition(MX_VIN)
    else:
      parser.error('invalid VEHICLE type, must be \'m3\' or \'mx\'')
  else:
    parser.print_help()


if __name__ == '__main__':
  parser = argparse.ArgumentParser(
    prog='climate.py',
    description='Sets up crontab for starting the car HVAC based on references stored in a Google Sheet.',
    formatter_class=CustomHelpFormatter
  )
  group = parser.add_mutually_exclusive_group()
  group.add_argument(
    '-t', 
    '--start', 
    help='starts pre-conditioning for a vehicle; VEHICLE can be \'m3\' or \'mx\'',
    nargs=1,
    metavar='VEHICLE'
  )
  group.add_argument(
    '-p', 
    '--stop', 
    help='stops pre-conditioning for a vehicle; VEHICLE can be \'m3\' or \'mx\'',
    nargs=1,
    metavar='VEHICLE'
  )

  main(parser)