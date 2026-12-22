from common.utilities import delete_cron, config


##
# Script to clean up crontabs created for Tesla Climate, Charge Check, and
# Software Update.  Should be set to run in the middle of the day as all
# the crontabs are set for evening or early morning.
#
# author: mjhwa@yahoo.com
##
def main():
  for vehicle in ('m3', 'mx'):
    delete_cron(f'{config["cron"]["climate_start"]}{vehicle} {config["cron"]["redirect"]}')
    delete_cron(f'{config["cron"]["climate_stop"]}{vehicle} {config["cron"]["redirect"]}')

    delete_cron(f'{config["cron"]["charge_check"]}{vehicle} {config["cron"]["redirect"]}')

    delete_cron(f'{config["cron"]["software_update"]}{vehicle} {config["cron"]["redirect"]}')


if __name__ == '__main__':
  main()