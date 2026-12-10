import requests
import urllib3
import json
import zoneinfo
import time
import os

from common.influxdb import get_db_client
from common.crypto import encrypt
from common.tokenutil import PYNACL_KEY
from common.logutil import log
from common.configutil import get_filepath, get_config
from common.constants import WAIT_TIME
from datetime import datetime

LOCAL_TOKEN = get_filepath('tesla_local_token')
EXPIRED_TOKEN_MESSAGE = 'Invalid bearer token'


##
# Retrieves dictionary of local configuration values
# for direct access to the Tesla Energy Gateway.
#
# author: mjhwa@yahoo.com
##
def get_local_config():
  return get_config(get_filepath('local_config'), PYNACL_KEY)

local_config = get_local_config()
USERNAME = local_config['energy']['email']
PASSWORD = local_config['energy']['password']
BASE_URL = local_config['energy']['base_url']
PAC = zoneinfo.ZoneInfo(local_config['general']['timezone'])


###
# Centralize repetitive URL construction.
#
# author: mjhwa@yahoo.com
##
def get_url(command):
  return BASE_URL + command


###
# Centralize retries when responses fail and re-auth of local token.
#
# author: mjhwa@yahoo.com
##
def send_get(url):
  while True:
    try:
      response = send_request('GET', url, get_local_token()['tesla']['token'], None)
    except Exception as e:
      log().warning('Retry send_get(): %s', e)
      time.sleep(WAIT_TIME)
      continue

    resp = json.loads(response.text)

    if response.status_code != 200:
      # Detect expired local token and re-auth
      if 'message' in resp and resp['message'] == EXPIRED_TOKEN_MESSAGE:
        auth_local_token()
        continue

      log().warning('Retry send_get(): %s', response.status_code)
      time.sleep(WAIT_TIME)
      continue

    return resp


###
# Helper function for HTTP Requests.
#
# author: mjhwa@yahoo.com
##
def send_request(method, url, token=None, payload=None):
  urllib3.disable_warnings(urllib3.exceptions.InsecureRequestWarning)

  return requests.request(
    method,
    url, 
    **({'json': payload} if payload else {}),
    **({'headers': {'authorization': f'Bearer {token}'}} if token else {}),
    verify=False
  )


##
# Authenicates directly to the Tesla Energy Gateway to
# get a token for direct API calls.
#
# author: mjhwa@yahoo.com
##
def auth_local_token():
  payload = {
    'username': 'customer',
    'email': USERNAME,
    'password': PASSWORD,
    'force_sm_off': False
  }

  response = json.loads(send_request('POST', get_url('/login/Basic'), payload=payload).text)

  message = f'[tesla]\ntoken={response["token"]}\n'

  # Encrypt config file
  encrypt(message, LOCAL_TOKEN, PYNACL_KEY)


##
# Retrieves dictionary for a local token for direct 
# access to the Tesla Energy Gateway.
#
# author: mjhwa@yahoo.com
##
def get_local_token():
  # Check for the file which stores the latest local token
  if not os.path.exists(LOCAL_TOKEN):
    auth_local_token()

  return get_config(LOCAL_TOKEN, PYNACL_KEY)


##
# Writes live energy data to InfluxDB, accessed locally
# from the Tesla Energy Gateway.
#
# author: mjhwa@yahoo.com
##
def write_local_live_site_telemetry():
  try:
    while True:
      data = get_local_meters_aggregates()

      # check for missing data and retry
      if any(x is None for x in get_check_list(data)):
        log().warning('Retry write_local_live_site_telemetry(), get_local_meters_aggregates() '
                      'returned None for one or more elements: %s', data)
        time.sleep(WAIT_TIME)
        continue

      break

    json_body = []

    json_body.append({
      'measurement': 'energy_live',
      'tags': {
        'source': 'solar_power'
      },
      'time': split_timestamp(data['solar']['last_communication_time']),
      'fields': {
        'value': float(data['solar']['instant_power'])
      }
    })

    json_body.append({
      'measurement': 'energy_live',
      'tags': {
        'source': 'battery_power'
      },
      'time': split_timestamp(data['battery']['last_communication_time']),
      'fields': {
        'value': float(data['battery']['instant_power'])
      }
    })

    json_body.append({
      'measurement': 'energy_live',
      'tags': {
        'source': 'grid_power'
      },
      'time': split_timestamp(data['site']['last_communication_time']),
      'fields': {
        'value': float(data['site']['instant_power'])
      }
    })

    json_body.append({
      'measurement': 'energy_live',
      'tags': {
        'source': 'load_power'
      },
      'time': split_timestamp(data['load']['last_communication_time']),
      'fields': {
        'value': float(data['load']['instant_power'])
      }
    })

    timestamp = datetime.now().replace(tzinfo=PAC).strftime('%Y-%m-%dT%H:%M:%S.%f%z')
    while True:
      data = get_local_system_status_soe()

      if data['percentage'] is None:
        log().warning('Retry write_local_live_site_telemetry(), get_local_system_status_soe() '
                      'returned None for percentage: %s', data)
        time.sleep(WAIT_TIME)
        continue

      break

    json_body.append({
      'measurement': 'energy_live',
      'tags': {
        'source': 'percentage_charged'
      },
      'time': split_timestamp(timestamp),  
      'fields': {
        'value': float(data['percentage'])
      }
    })

    # Write to Influxdb
    client = get_db_client()
    client.switch_database('live')
    client.write_points(json_body)
    client.close()
  except Exception as e:
    log().error('write_local_live_site_telemetry(): %s', e, exc_info=True)


##
# List of data points to check for missing data in the vehicle response. 
#
# author: mjhwa@yahoo.com
##
def get_check_list(data):
  data = data or {}
  solar = data.get('solar') or {}
  battery = data.get('battery') or {}
  site = data.get('site') or {}
  load = data.get('load') or {}

  return [
    solar.get('last_communication_time'),
    solar.get('instant_power'),
    battery.get('last_communication_time'),
    battery.get('instant_power'),
    site.get('last_communication_time'),
    site.get('instant_power'),
    load.get('last_communication_time'),
    load.get('instant_power'),
  ]


##
# Retrieves site energy data locally from the Tesla 
# Energy Gateway.
#
# author: mjhwa@yahoo.com
##
def get_local_meters_aggregates():
  return send_get(get_url('/meters/aggregates'))


##
# Retrieves battery charge state locally from the Tesla 
# Energy Gateway.
#
# author: mjhwa@yahoo.com
##
def get_local_system_status_soe():
  return send_get(get_url('/system_status/soe'))


##
# Provides information on batteries and inverters.
#
# author: mjhwa@yahoo.com
##
def get_local_system_status():
  return send_get(get_url('/system_status'))


##
# Removes the nanoseconds in the timestamp provided by the
# local Tesla Gateway that sometimes gives less digits and
# breaks the timestamp string format function.
#
# author: mjhwa@yahoo.com
##
def split_timestamp(timestamp):
  if timestamp.split('.', 1)[1].find('-') > -1:
    timestamp = timestamp.split('.', 1)[0] + '-' + timestamp.split('.', 1)[1].split('-', 1)[1]
  elif timestamp.split('.', 1)[1].find('+') > -1:
    timestamp = timestamp.split('.', 1)[0] + '+' + timestamp.split('.', 1)[1].split('+', 1)[1]
  
  return datetime.strptime(timestamp, '%Y-%m-%dT%H:%M:%S%z')


##
# Set on a 5 minute interval in crontab.
#
# author: mjhwa@yahoo.com
##
def main():
  write_local_live_site_telemetry()


if __name__ == '__main__':
  main()