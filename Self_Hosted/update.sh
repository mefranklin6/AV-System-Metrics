#!/usr/bin/env bash
#
# Self-update guard: keep this comment, the block of '#' lines, and the check
# after it at the very top of the file.
#
# update.sh installs a new copy of itself. Earlier releases copied the new file
# over the running one in place, so bash went on to read the NEW file from the
# byte offset where it had stopped in the old one (11574 to 17193 bytes into the
# file, depending on the release). Every one of those offsets falls inside the
# block below, whose lines hold nothing but '#' characters, so bash reads only
# comments and then reaches the check, which stops the old updater before it
# runs anything else. Running the update again with this version finishes it.
#
# This version cannot be affected itself: it installs files with an atomic
# rename and its body is the main() function, which bash reads completely
# before running any of it.
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
###############################################################################
if [[ "$(declare -p MANAGED_FILES 2>/dev/null)" == 'declare -ar '* ]]; then
  printf '%s\n' \
    'ERROR: the previous update.sh replaced itself while it was running and was stopped.' \
    'The new stack files are installed, but .env was not merged and no container was changed.' \
    'Run the update again to finish it: bash update.sh' >&2
  exit 1
fi

set -Eeuo pipefail

main() {
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
REPOSITORY_URL="${AVSM_REPOSITORY_URL:-https://raw.githubusercontent.com/mefranklin6/AV-System-Metrics}"
AVSM_REF="${AVSM_REF:-main}"
CHECK_ONLY=false
SKIP_DATABASE_BACKUP=false
BACKUP_LOCATION=""
WORKSTATION_DESTINATION=""
BACKUP_ROOT=""
STAGE_DIR=""
UPDATE_STARTED=false
UPDATE_MARKER_PENDING=false
UPDATE_START_TIME=""
UPDATE_OUTCOME=""

usage() {
  cat <<'EOF'
Usage: ./update.sh [options]

Download and apply the latest AV-System-Metrics self-hosted stack.

Options:
  --ref REF                 Update from a branch, tag, or commit (default: main)
  --check                   Download, merge, and validate without changing anything
  --skip-database-backup    Update without a PostgreSQL backup (prompts on a terminal)
  --backup-location PLACE   Backup on server or workstation (prompts on a terminal)
  --backup-dir PATH         Absolute server directory for backups
                            (default: <stack directory>/.avsm-backups)
  --workstation-destination USER@HOST:/absolute/path
                            SCP destination directory on the workstation
                            (Windows: USER@HOST:/C:/path)
  -h, --help                Show this help

Environment overrides:
  AVSM_REF                  Same as --ref
  AVSM_REPOSITORY_URL       Raw repository base URL (primarily for testing)
EOF
}

die() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

warn() {
  printf 'WARNING: %s\n' "$*" >&2
}

cleanup() {
  local status=$?
  local outcome
  trap - EXIT INT TERM HUP
  if [[ "$UPDATE_STARTED" == true ]]; then
    outcome="${UPDATE_OUTCOME:-$(lifecycle_outcome "$status")}"
    if [[ "$UPDATE_MARKER_PENDING" == true ]]; then
      if ! record_lifecycle_event 'Update started' "$UPDATE_START_TIME"; then
        warn "could not record the update start marker in the database"
        status=1
      fi
    fi
    if ! record_lifecycle_event "Update stopped: $outcome"; then
      warn "could not record the update stop marker in the database"
      status=1
    fi
  fi
  if [[ -n "$STAGE_DIR" && "$STAGE_DIR" == "$SCRIPT_DIR"/.avsm-update.tmp.* ]]; then
    rm -rf -- "$STAGE_DIR"
  fi
  rm -f -- "$SCRIPT_DIR"/.avsm-new.*
  exit "$status"
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

while (($#)); do
  case "$1" in
    --ref)
      (($# >= 2)) || die "--ref requires a value"
      AVSM_REF="$2"
      shift 2
      ;;
    --check)
      CHECK_ONLY=true
      shift
      ;;
    --skip-database-backup)
      SKIP_DATABASE_BACKUP=true
      shift
      ;;
    --backup-location)
      (($# >= 2)) || die "--backup-location requires a value"
      BACKUP_LOCATION="$2"
      shift 2
      ;;
    --backup-dir)
      (($# >= 2)) || die "--backup-dir requires a value"
      BACKUP_ROOT="$2"
      shift 2
      ;;
    --workstation-destination)
      (($# >= 2)) || die "--workstation-destination requires a value"
      WORKSTATION_DESTINATION="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "unknown option: $1"
      ;;
  esac
done

[[ "$AVSM_REF" =~ ^[A-Za-z0-9._/-]+$ && "$AVSM_REF" != *..* ]] || die "invalid update ref: $AVSM_REF"
[[ -f "$SCRIPT_DIR/.env" ]] || die ".env was not found in $SCRIPT_DIR"
cd "$SCRIPT_DIR"

for command_name in curl docker awk mktemp; do
  command -v "$command_name" >/dev/null 2>&1 || die "required command not found: $command_name"
done

# The Compose files use depends_on "required: false", added in Compose 2.20.
require_compose_version() {
  local version
  version="$(docker compose version --short 2>/dev/null)" || die "Docker Compose v2 is required"
  version="${version#v}"
  if [[ "$version" =~ ^([0-9]+)\.([0-9]+) ]]; then
    if ((10#${BASH_REMATCH[1]} < 2 || (10#${BASH_REMATCH[1]} == 2 && 10#${BASH_REMATCH[2]} < 20))); then
      die "Docker Compose $version is too old; upgrade the Docker Compose plugin to version 2.20 or newer"
    fi
  else
    warn "could not read the Docker Compose version; version 2.20 or newer is required"
  fi
}
require_compose_version

STAGE_DIR="$(mktemp -d "$SCRIPT_DIR/.avsm-update.tmp.XXXXXX")"
EMPTY_TEMPLATE="$STAGE_DIR/empty.env.example"
MERGED_ENV="$STAGE_DIR/.env"
MERGE_REPORT="$STAGE_DIR/env-merge-report.txt"
: > "$EMPTY_TEMPLATE"
: > "$MERGE_REPORT"

readonly -a MANAGED_FILES=(
  docker-compose.yml
  docker-compose.database-expose-false.yml
  docker-compose.database-expose-true.yml
  docker-compose.api-false.yml
  docker-compose.api-true.yml
  .env.example
  update.sh
  maintenance.sh
  lifecycle-events.sh
)

printf 'Downloading self-hosted files from %s at ref %s...\n' "$REPOSITORY_URL" "$AVSM_REF"
for managed_file in "${MANAGED_FILES[@]}"; do
  download_url="${REPOSITORY_URL}/${AVSM_REF}/Self_Hosted/${managed_file}"
  curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location \
    --retry 3 --output "$STAGE_DIR/$managed_file" "$download_url"
  [[ -s "$STAGE_DIR/$managed_file" ]] || die "downloaded file is empty: $managed_file"
done

source "$STAGE_DIR/lifecycle-events.sh"

merge_env() {
  local base_template="$1"
  local local_env="$2"
  local new_template="$3"
  local output_env="$4"
  local report_file="$5"

  awk \
    -v base_file="$base_template" \
    -v local_file="$local_env" \
    -v new_file="$new_template" \
    -v report_file="$report_file" \
    -v managed_marker='#### Do not modify below this line ####' '
    function parse_setting(line,    normalized, equals_at, candidate) {
      normalized = line
      sub(/^[[:space:]]*/, "", normalized)
      sub(/\r$/, "", normalized)
      if (normalized == "" || substr(normalized, 1, 1) == "#") {
        return 0
      }

      equals_at = index(normalized, "=")
      if (equals_at < 2) {
        return -1
      }

      candidate = substr(normalized, 1, equals_at - 1)
      sub(/[[:space:]]*$/, "", candidate)
      if (candidate !~ /^[A-Za-z_][A-Za-z0-9_]*$/) {
        return -1
      }

      parsed_key = candidate
      parsed_value = substr(normalized, equals_at + 1)
      return 1
    }

    FILENAME == base_file {
      parsed = parse_setting($0)
      if (parsed == 1) {
        if (parsed_key in base_seen) {
          print "ERROR\tDuplicate setting in previous .env.example: " parsed_key >> report_file
          errors = 1
        }
        base_seen[parsed_key] = 1
        base_value[parsed_key] = parsed_value
      } else if (parsed == -1) {
        print "ERROR\tUnsupported line in previous .env.example at line " FNR >> report_file
        errors = 1
      }
      next
    }

    FILENAME == local_file {
      parsed = parse_setting($0)
      if (parsed == 1) {
        if (parsed_key in local_seen) {
          print "ERROR\tDuplicate setting in .env: " parsed_key >> report_file
          errors = 1
        }
        local_seen[parsed_key] = 1
        local_value[parsed_key] = parsed_value
      } else if (parsed == -1) {
        print "ERROR\tUnsupported line in .env at line " FNR >> report_file
        errors = 1
      }
      next
    }

    FILENAME == new_file {
      parsed = parse_setting($0)
      if (parsed == 0) {
        marker = $0
        sub(/\r$/, "", marker)
        sub(/^[[:space:]]+/, "", marker)
        sub(/[[:space:]]+$/, "", marker)
        if (marker == managed_marker) {
          # Settings below this marker select the Compose files. They always
          # take the template value, even without a previous template.
          managed_section = 1
        }
        print $0
        next
      }
      if (parsed == -1) {
        print "ERROR\tUnsupported line in new .env.example at line " FNR >> report_file
        errors = 1
        next
      }
      if (parsed_key in new_seen) {
        print "ERROR\tDuplicate setting in new .env.example: " parsed_key >> report_file
        errors = 1
        next
      }

      key = parsed_key
      upstream_value = parsed_value
      new_seen[key] = 1

      if (!(key in local_seen)) {
        selected_value = upstream_value
        print "NEW\t" key >> report_file
      } else if (managed_section) {
        selected_value = upstream_value
        if (local_value[key] != upstream_value) {
          print "MANAGED\t" key >> report_file
        }
        if ((key in base_seen) && local_value[key] != base_value[key]) {
          print "MANAGED_LOCAL_EDIT\t" key >> report_file
        }
      } else if (!(key in base_seen)) {
        selected_value = local_value[key]
      } else if (upstream_value != base_value[key] && local_value[key] == base_value[key]) {
        selected_value = upstream_value
        print "DEFAULT_UPDATED\t" key >> report_file
      } else if (upstream_value != base_value[key] && local_value[key] != base_value[key] && local_value[key] != upstream_value) {
        selected_value = local_value[key]
        print "CONFLICT\t" key >> report_file
      } else {
        selected_value = local_value[key]
      }

      print key "=" selected_value
      next
    }

    END {
      retired_header_printed = 0
      for (key in local_seen) {
        if (!(key in new_seen)) {
          if (!retired_header_printed) {
            print ""
            print "# Settings retained from the previous .env but no longer present in .env.example."
            print "# Review these settings; a future update may require removing them."
            retired_header_printed = 1
          }
          print key "=" local_value[key]
          print "RETIRED\t" key >> report_file
        }
      }

      if (errors) {
        exit 2
      }
    }
  ' "$base_template" "$local_env" "$new_template" > "$output_env"
}

# Settings renamed when the optional Analytics API became the API server
# (avsm-api), as OLD=NEW pairs. They are renamed in both the previous template
# and the local .env before the merge, so local values carry over under the
# new names. ANALYTICS_API_IMAGE is not renamed: it names the retired image.
# ANALYTICS_API_TOKEN is not renamed either: API tokens are created with the
# avsm-api command and stored as hashes in the database.
readonly -a RENAMED_SETTINGS=(
  ENABLE_ANALYTICS_API=ENABLE_API
  ANALYTICS_DB_PASSWORD=API_DB_PASSWORD
  ANALYTICS_HOST=API_HOST
  ANALYTICS_PORT=API_PORT
  ANALYTICS_ALLOWED_NET=API_ALLOWED_NET
  ANALYTICS_CORS_ORIGINS=API_CORS_ORIGINS
  ANALYTICS_PROVISION_TIMEOUT=API_PROVISION_TIMEOUT
  ANALYTICS_API_PULL_POLICY=API_PULL_POLICY
  ANALYTICS_API_CPUS=API_CPUS
  ANALYTICS_API_MEMORY_LIMIT=API_MEMORY_LIMIT
  ANALYTICS_API_PIDS_LIMIT=API_PIDS_LIMIT
)

# rename_settings INPUT OUTPUT [REPORT] copies INPUT, renaming each old setting
# unless the file already sets the new name. Renames are listed in REPORT.
rename_settings() {
  local input="$1"
  local output="$2"
  local report_file="${3:-}"
  local IFS=' '
  awk -v pairs="${RENAMED_SETTINGS[*]}" -v report_file="$report_file" '
    function setting_key(line,    key) {
      if (line !~ /^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*[[:space:]]*=/) {
        return ""
      }
      key = line
      sub(/^[[:space:]]*/, "", key)
      sub(/[[:space:]]*=.*/, "", key)
      return key
    }
    BEGIN {
      count = split(pairs, list, " ")
      for (i = 1; i <= count; i++) {
        split(list[i], pair, "=")
        renamed[pair[1]] = pair[2]
      }
    }
    FNR == NR {
      key = setting_key($0)
      if (key != "") {
        present[key] = 1
      }
      next
    }
    {
      line = $0
      key = setting_key(line)
      if (key != "" && (key in renamed) && !(renamed[key] in present)) {
        sub(key, renamed[key], line)
        if (report_file != "") {
          print "RENAMED\t" key " -> " renamed[key] >> report_file
        }
      }
      print line
    }
  ' "$input" "$input" > "$output"
}

BASE_TEMPLATE="$SCRIPT_DIR/.env.example"
if [[ ! -f "$BASE_TEMPLATE" ]]; then
  BASE_TEMPLATE="$EMPTY_TEMPLATE"
  warn "no previous .env.example was found; local values will be preserved conservatively, except the managed Compose settings at the end of the template"
fi
rename_settings "$BASE_TEMPLATE" "$STAGE_DIR/previous.env.example"
rename_settings "$SCRIPT_DIR/.env" "$STAGE_DIR/local.env" "$MERGE_REPORT"

if ! merge_env "$STAGE_DIR/previous.env.example" "$STAGE_DIR/local.env" "$STAGE_DIR/.env.example" "$MERGED_ENV" "$MERGE_REPORT"; then
  cat "$MERGE_REPORT" >&2
  die ".env could not be merged; no live files were changed"
fi

report_count() {
  local category="$1"
  awk -F '\t' -v category="$category" '$1 == category { count++ } END { print count + 0 }' "$MERGE_REPORT"
}

print_report_category() {
  local category="$1"
  local heading="$2"
  local count
  count="$(report_count "$category")"
  if ((count > 0)); then
    printf '%s (%s):\n' "$heading" "$count"
    awk -F '\t' -v category="$category" '$1 == category { print "  - " $2 }' "$MERGE_REPORT"
  fi
}

print_report_category RENAMED "Settings renamed (values kept)"
print_report_category NEW "New settings added with their template defaults"
print_report_category DEFAULT_UPDATED "Unmodified settings updated to new template defaults"
print_report_category CONFLICT "Conflicts; local values were kept"
print_report_category RETIRED "Settings retained for review because they left the template"
print_report_category MANAGED "Managed settings below '#### Do not modify below this line ####' replaced with the new template values"
if (($(report_count MANAGED_LOCAL_EDIT) > 0)); then
  awk -F '\t' '$1 == "MANAGED_LOCAL_EDIT" { print $2 }' "$MERGE_REPORT" | while IFS= read -r edited_setting; do
    warn "$edited_setting was changed locally below '#### Do not modify below this line ####' and is replaced with the template value"
  done
  warn "Compose files you added to COMPOSE_FILE are no longer loaded, and 'docker compose up --remove-orphans' removes the containers of their services"
  warn "run 'bash update.sh --check' to preview, and keep extra services in a separate Compose project"
fi

env_value() {
  local env_file="$1"
  local setting_name="$2"
  awk -v setting_name="$setting_name" '
    /^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*[[:space:]]*=/ {
      line = $0
      sub(/^[[:space:]]*/, "", line)
      equals_at = index(line, "=")
      key = substr(line, 1, equals_at - 1)
      sub(/[[:space:]]*$/, "", key)
      if (key == setting_name) {
        value = substr(line, equals_at + 1)
        sub(/\r$/, "", value)
        if (value ~ /^".*"$/ || value ~ /^\047.*\047$/) {
          value = substr(value, 2, length(value) - 2)
        }
        print value
        exit
      }
    }
  ' "$env_file"
}

# Mirror COMPOSE_FILE in .env: the base file plus one overlay per true/false flag.
# Strict mode (the downloaded stack) rejects invalid flags and missing overlays.
# Lenient mode (the installed stack) skips overlays that an older install lacks,
# and also reads ENABLE_ANALYTICS_API, the flag of installs from before the
# Analytics API became the API server.
compose_file_arguments() {
  local env_file="$1"
  local compose_directory="$2"
  local strict="$3"
  local setting_name flag_value overlay_file
  local -a flag_settings=(EXPOSE_DATABASE ENABLE_API)
  [[ "$strict" == true ]] || flag_settings+=(ENABLE_ANALYTICS_API)
  COMPOSE_FILE_ARGUMENTS=(-f "$compose_directory/docker-compose.yml")
  for setting_name in "${flag_settings[@]}"; do
    flag_value="$(env_value "$env_file" "$setting_name")"
    case "$flag_value" in
      true|false) ;;
      *)
        [[ "$strict" != true ]] || die "$setting_name must be either true or false"
        continue
        ;;
    esac
    case "$setting_name" in
      EXPOSE_DATABASE) overlay_file="docker-compose.database-expose-${flag_value}.yml" ;;
      ENABLE_API) overlay_file="docker-compose.api-${flag_value}.yml" ;;
      ENABLE_ANALYTICS_API) overlay_file="docker-compose.analytics-${flag_value}.yml" ;;
    esac
    if [[ -f "$compose_directory/$overlay_file" ]]; then
      COMPOSE_FILE_ARGUMENTS+=(-f "$compose_directory/$overlay_file")
    elif [[ "$strict" == true ]]; then
      die "Compose overlay is missing: $overlay_file"
    fi
  done
}

# Fail before any downtime when the optional API server would refuse to start.
# These rules mirror Self_Hosted/api (config.go and provision.go); change both
# together. Only setting names are reported; values are never printed.
validate_api_settings() {
  local env_file="$1"
  local LC_ALL=C
  local reader_password auth_password database_password provision_timeout setting password
  reader_password="$(env_value "$env_file" API_DB_PASSWORD)"
  auth_password="$(env_value "$env_file" API_AUTH_DB_PASSWORD)"
  database_password="$(env_value "$env_file" POSTGRES_PASSWORD)"

  for setting in API_DB_PASSWORD API_AUTH_DB_PASSWORD; do
    password="$reader_password"
    [[ "$setting" == API_DB_PASSWORD ]] || password="$auth_password"
    [[ -n "$password" ]] || die "$setting is required when ENABLE_API=true"
    [[ "$password" != 'change_me_url_safe_api_password' && "$password" != 'change_me_url_safe_auth_password' ]] \
      || die "$setting must be changed from the .env.example value when ENABLE_API=true"
    [[ "$password" =~ ^[A-Za-z0-9._~-]{16,128}$ ]] || die "$setting must be 16 to 128 characters using only A-Z a-z 0-9 . _ ~ -"
    [[ "$password" != "$database_password" ]] || die "$setting must not reuse POSTGRES_PASSWORD"
  done
  [[ "$auth_password" != "$reader_password" ]] || die "API_AUTH_DB_PASSWORD must be different from API_DB_PASSWORD"

  case "$(env_value "$env_file" ENABLE_DASHBOARD)" in
    ''|true|false) ;;
    *) die "ENABLE_DASHBOARD must be either true or false" ;;
  esac

  validate_duration_setting "$env_file" SESSION_IDLE_TIMEOUT 12h 300 2592000 5m 30d
  local idle_seconds="$DURATION_SECONDS"
  validate_duration_setting "$env_file" SESSION_MAX_AGE 7d 3600 7776000 1h 90d
  ((idle_seconds <= DURATION_SECONDS)) || die "SESSION_IDLE_TIMEOUT must not be longer than SESSION_MAX_AGE"

  # Live status rules, as loadMonitorSettings in Self_Hosted/api/config.go.
  validate_duration_setting "$env_file" MONITOR_OFFLINE_MIN 3m 60 86400 1m 1d
  validate_duration_setting "$env_file" MONITOR_FLAP_WINDOW 30m 300 86400 5m 1d
  validate_int_setting "$env_file" MONITOR_FLAP_MIN_CHANGES 2 100
  validate_int_setting "$env_file" STATUS_LOOKBACK_DAYS 1 365

  # The updater waits for provisioning, so it needs the limit in seconds. Only
  # whole hours, minutes, and seconds are accepted (Go accepts more forms).
  provision_timeout="$(env_value "$env_file" API_PROVISION_TIMEOUT)"
  provision_timeout="${provision_timeout:-15m}"
  [[ "$provision_timeout" =~ ^(([0-9]{1,3})h)?(([0-9]{1,5})m)?(([0-9]{1,6})s)?$ ]] || die "API_PROVISION_TIMEOUT must be whole hours, minutes, or seconds, such as 15m, 1h, or 1h30m"
  API_PROVISION_SECONDS=$((10#${BASH_REMATCH[2]:-0} * 3600 + 10#${BASH_REMATCH[4]:-0} * 60 + 10#${BASH_REMATCH[6]:-0}))
  ((API_PROVISION_SECONDS > 0)) || die "API_PROVISION_TIMEOUT must be longer than zero"

  validate_tls_settings "$env_file"
}

# validate_duration_setting ENV NAME DEFAULT MIN_SECONDS MAX_SECONDS MIN_TEXT MAX_TEXT
# accepts whole days (7d) or whole hours, minutes, and seconds (12h, 1h30m),
# as parseLongDuration in Self_Hosted/api/config.go, and sets DURATION_SECONDS.
validate_duration_setting() {
  local env_file="$1" name="$2" value
  value="$(env_value "$env_file" "$name")"
  value="${value:-$3}"
  if [[ "$value" =~ ^([0-9]{1,4})d$ ]]; then
    DURATION_SECONDS=$((10#${BASH_REMATCH[1]} * 86400))
  elif [[ -n "$value" && "$value" =~ ^(([0-9]{1,5})h)?(([0-9]{1,6})m)?(([0-9]{1,7})s)?$ ]]; then
    DURATION_SECONDS=$((10#${BASH_REMATCH[2]:-0} * 3600 + 10#${BASH_REMATCH[4]:-0} * 60 + 10#${BASH_REMATCH[6]:-0}))
  else
    die "$name must be a duration such as 12h, 90m, or 7d"
  fi
  ((DURATION_SECONDS >= $4 && DURATION_SECONDS <= $5)) || die "$name must be between $6 and $7"
}

# validate_int_setting ENV NAME MIN MAX accepts an empty value (the default)
# or a whole number from MIN to MAX, as parseIntSetting in Self_Hosted/api/config.go.
validate_int_setting() {
  local env_file="$1" name="$2" value
  value="$(env_value "$env_file" "$name")"
  [[ -z "$value" ]] && return 0
  [[ "$value" =~ ^[0-9]{1,6}$ ]] && ((10#$value >= $3 && 10#$value <= $4)) \
    || die "$name must be a whole number from $3 to $4"
}

# TLS_MODE and TLS_HOSTNAMES, as in Self_Hosted/api (loadTLSConfig and
# parseTLSHostnames). Compose defaults TLS_MODE to self-signed.
validate_tls_settings() {
  local env_file="$1"
  local LC_ALL=C
  local tls_mode hostnames remaining name position=0 octet
  local dns_label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
  tls_mode="$(env_value "$env_file" TLS_MODE)"
  tls_mode="${tls_mode:-self-signed}"
  tls_mode="${tls_mode,,}"
  case "$tls_mode" in
    self-signed|provided|off) ;;
    *) die "TLS_MODE must be self-signed, provided, or off" ;;
  esac

  hostnames="$(env_value "$env_file" TLS_HOSTNAMES)"
  if [[ "$hostnames" == *[![:space:]]* ]]; then
    remaining="$hostnames,"
    while [[ -n "$remaining" ]]; do
      name="${remaining%%,*}"
      remaining="${remaining#*,}"
      position=$((position + 1))
      ((position <= 32)) || die "TLS_HOSTNAMES may list at most 32 names"
      name="${name#"${name%%[![:space:]]*}"}"
      name="${name%"${name##*[![:space:]]}"}"
      name="${name,,}"
      name="${name%.}"
      [[ -n "$name" ]] || die "TLS_HOSTNAMES entry $position is empty (remove extra commas)"
      if [[ "$name" =~ ^[0-9.]+$ ]]; then
        # Digits and dots only: it must be an IPv4 address.
        [[ "$name" =~ ^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]] ||
          die "TLS_HOSTNAMES entry $position must be a host name (such as avsm.example.edu) or an IP address; wildcards are not supported"
        for octet in "${BASH_REMATCH[@]:1}"; do
          ((10#$octet <= 255)) ||
            die "TLS_HOSTNAMES entry $position must be a host name (such as avsm.example.edu) or an IP address; wildcards are not supported"
        done
      elif [[ "$name" == *:* ]]; then
        name="${name#[}"
        name="${name%]}"
        [[ "$name" =~ ^[0-9a-f:.]+$ && "$name" != *%* ]] ||
          die "TLS_HOSTNAMES entry $position must be a host name (such as avsm.example.edu) or an IP address; wildcards are not supported"
      else
        [[ ${#name} -le 253 && "$name" =~ ^$dns_label(\.$dns_label)*$ ]] ||
          die "TLS_HOSTNAMES entry $position must be a host name (such as avsm.example.edu) or an IP address; wildcards are not supported"
      fi
    done
  fi

  case "$tls_mode" in
    self-signed)
      ((position > 0)) || die "TLS_HOSTNAMES is required when TLS_MODE=self-signed: list the host names and IP addresses clients use to reach the server"
      ;;
    provided)
      [[ -f "$SCRIPT_DIR/tls/tls.crt" ]] || die "TLS_MODE=provided needs the certificate chain in tls/tls.crt next to docker-compose.yml"
      [[ -f "$SCRIPT_DIR/tls/tls.key" ]] || die "TLS_MODE=provided needs the private key in tls/tls.key next to docker-compose.yml"
      ;;
  esac
}

compose_file_arguments "$MERGED_ENV" "$STAGE_DIR" true
NEW_ENABLE_API="$(env_value "$MERGED_ENV" ENABLE_API)"
API_PROVISION_SECONDS=900
if [[ "$NEW_ENABLE_API" == true ]]; then
  validate_api_settings "$MERGED_ENV"
fi
# API tokens live in the database (avsm-api token create); a token list left in
# .env from an earlier version is never read.
for retired_token_setting in API_TOKENS ANALYTICS_API_TOKEN; do
  case "$(env_value "$MERGED_ENV" "$retired_token_setting")" in
    '' | change-me-long-random-api-token | change-me-long-random-analytics-token) ;;
    *) warn "$retired_token_setting in .env is not used: create a token for each app with: docker compose exec avsm-api /app/avsm-api token create --name \"<app name>\", then remove $retired_token_setting from .env" ;;
  esac
done

printf 'Validating the downloaded Compose configuration...\n'
docker compose \
  --env-file "$MERGED_ENV" \
  "${COMPOSE_FILE_ARGUMENTS[@]}" \
  config --quiet

postgres_image() {
  local env_file="$1"
  local compose_directory="$2"
  local strict="$3"
  compose_file_arguments "$env_file" "$compose_directory" "$strict"
  # Name the service: other services (such as api-db-disable) also run
  # a postgres image, and only the database's own image matters here.
  docker compose \
    --env-file "$env_file" \
    "${COMPOSE_FILE_ARGUMENTS[@]}" \
    config --images postgres | awk '/(^|\/)postgres:[0-9]+/ { print; exit }'
}

postgres_major() {
  local image="$1"
  if [[ "$image" =~ (^|/)postgres:([0-9]+)($|[-.]) ]]; then
    printf '%s\n' "${BASH_REMATCH[2]}"
  fi
}

if [[ -f "$SCRIPT_DIR/docker-compose.yml" ]]; then
  OLD_POSTGRES_IMAGE="$(postgres_image "$SCRIPT_DIR/.env" "$SCRIPT_DIR" false)"
  NEW_POSTGRES_IMAGE="$(postgres_image "$MERGED_ENV" "$STAGE_DIR" true)"
  OLD_POSTGRES_MAJOR="$(postgres_major "$OLD_POSTGRES_IMAGE")"
  NEW_POSTGRES_MAJOR="$(postgres_major "$NEW_POSTGRES_IMAGE")"
  if [[ -n "$OLD_POSTGRES_MAJOR" && -n "$NEW_POSTGRES_MAJOR" && "$OLD_POSTGRES_MAJOR" != "$NEW_POSTGRES_MAJOR" ]]; then
    die "automatic PostgreSQL major-version updates are not supported (${OLD_POSTGRES_MAJOR} to ${NEW_POSTGRES_MAJOR}); perform a documented database migration instead"
  fi
fi

if [[ "$CHECK_ONLY" == true ]]; then
  printf 'Check complete. The downloaded files and merged .env are valid; no live files were changed.\n'
  exit 0
fi

if [[ "$SKIP_DATABASE_BACKUP" == false && -t 0 ]]; then
  read -r -p 'Back up the PostgreSQL database before updating? [Y/n]: ' database_choice || die "could not read database backup choice"
  case "$database_choice" in
    ''|[Yy]|[Yy][Ee][Ss]) ;;
    [Nn]|[Nn][Oo]) SKIP_DATABASE_BACKUP=true ;;
    *) die "answer y or n for the database backup" ;;
  esac
fi

if [[ -z "$BACKUP_LOCATION" && -n "$WORKSTATION_DESTINATION" ]]; then
  BACKUP_LOCATION=workstation
elif [[ -z "$BACKUP_LOCATION" && -n "$BACKUP_ROOT" ]]; then
  BACKUP_LOCATION=server
fi

if [[ -z "$BACKUP_LOCATION" ]]; then
  if [[ "$SKIP_DATABASE_BACKUP" == true ]]; then
    # Without a database dump, only the previous configuration is kept, in the
    # default server folder, so there is no location to ask about.
    BACKUP_LOCATION=server
    BACKUP_ROOT_PROMPT=false
  elif [[ -t 0 ]]; then
    printf 'Where should the pre-update backup be stored?\n  1) On this server\n  2) On your workstation via SCP\n'
    read -r -p 'Choose 1 or 2: ' backup_choice || die "could not read backup choice"
    case "$backup_choice" in
      1) BACKUP_LOCATION=server ;;
      2) BACKUP_LOCATION=workstation ;;
      *) die "choose 1 or 2 for the backup location" ;;
    esac
  else
    BACKUP_LOCATION=server
    printf 'No terminal available; using an on-server backup.\n'
  fi
fi

DEFAULT_BACKUP_ROOT="$SCRIPT_DIR/.avsm-backups"
case "$BACKUP_LOCATION" in
  server)
    [[ -z "$WORKSTATION_DESTINATION" ]] || die "--workstation-destination requires a workstation backup"
    if [[ -z "$BACKUP_ROOT" && -t 0 && "${BACKUP_ROOT_PROMPT:-true}" == true ]]; then
      printf 'The backup will be saved in a timestamped folder under:\n  %s\n' "$DEFAULT_BACKUP_ROOT"
      read -r -p 'Press Enter to accept, or type another absolute directory: ' BACKUP_ROOT || die "could not read backup directory"
    fi
    BACKUP_ROOT="${BACKUP_ROOT:-$DEFAULT_BACKUP_ROOT}"
    if [[ "$BACKUP_ROOT" == "~" || "$BACKUP_ROOT" == "~/"* ]]; then
      BACKUP_ROOT="$HOME${BACKUP_ROOT:1}"
    fi
    BACKUP_ROOT="${BACKUP_ROOT%/}"
    [[ "$BACKUP_ROOT" == /?* ]] || die "backup directory must be an absolute path other than /"
    ;;
  workstation)
    [[ -z "$BACKUP_ROOT" ]] || die "--backup-dir requires a server backup"
    # The backup is staged on the server, then copied to the workstation.
    BACKUP_ROOT="$DEFAULT_BACKUP_ROOT"
    command -v scp >/dev/null 2>&1 || die "scp is required for a workstation backup"
    if [[ -z "$WORKSTATION_DESTINATION" && -t 0 ]]; then
      read -r -p 'Workstation SCP destination (user@host:/absolute/path or user@host:/C:/path): ' WORKSTATION_DESTINATION || die "could not read workstation destination"
    fi
    # The user may contain '@' for domain accounts (scp splits at the last '@').
    # Paths are POSIX absolute (/path) or Windows drive (/C:/path or C:/path).
    # Set ports and keys with a Host alias in ~/.ssh/config.
    destination_pattern='^[A-Za-z0-9._@-]+@[A-Za-z0-9._-]+:(/?[A-Za-z]:)?/[A-Za-z0-9._/-]+$'
    [[ "$WORKSTATION_DESTINATION" =~ $destination_pattern && "$WORKSTATION_DESTINATION" != *..* ]] || die "workstation destination must be user@host:/absolute/path or user@host:/C:/path without spaces or '..'"
    ;;
  *) die "backup location must be server or workstation" ;;
esac

TIMESTAMP="$(date -u +%Y%m%dT%H%M%SZ)"
BACKUP_DIR="$BACKUP_ROOT/$TIMESTAMP"
mkdir -p -- "$BACKUP_DIR" || die "could not create backup directory $BACKUP_DIR"
if [[ "$BACKUP_ROOT" == "$DEFAULT_BACKUP_ROOT" ]]; then
  chmod 700 "$BACKUP_ROOT"
fi
chmod 700 "$BACKUP_DIR"

for managed_file in "${MANAGED_FILES[@]}" .env; do
  if [[ -f "$SCRIPT_DIR/$managed_file" ]]; then
    cp -p -- "$SCRIPT_DIR/$managed_file" "$BACKUP_DIR/$managed_file"
  fi
done
cp -- "$MERGE_REPORT" "$BACKUP_DIR/env-merge-report.txt"
chmod 600 "$BACKUP_DIR/.env" "$BACKUP_DIR/env-merge-report.txt" 2>/dev/null || true

if [[ "$SKIP_DATABASE_BACKUP" == false ]]; then
  if docker compose ps --services --status running 2>/dev/null | awk '$0 == "postgres" { found = 1 } END { exit !found }'; then
    printf 'Backing up PostgreSQL...\n'
    if docker compose exec -T postgres pg_dump -U metrics_user -d metrics -Fc > "$BACKUP_DIR/metrics.dump.part"; then
      mv -- "$BACKUP_DIR/metrics.dump.part" "$BACKUP_DIR/metrics.dump"
      chmod 600 "$BACKUP_DIR/metrics.dump"
    else
      rm -f -- "$BACKUP_DIR/metrics.dump.part"
      die "database backup failed; the stack was not changed (use --skip-database-backup only if you accept this risk)"
    fi
  else
    die "PostgreSQL is not running, so a backup cannot be made; the stack was not changed (start it or use --skip-database-backup)"
  fi
else
  warn "database backup explicitly skipped"
fi

if [[ "$BACKUP_LOCATION" == workstation ]]; then
  printf 'Copying pre-update backup to %s...\n' "$WORKSTATION_DESTINATION"
  if ! scp -r -- "$BACKUP_DIR" "$WORKSTATION_DESTINATION/"; then
    die "workstation backup transfer failed; the stack was not changed and the server backup remains at $BACKUP_DIR"
  fi
  BACKUP_RESULT="${WORKSTATION_DESTINATION%/}/$TIMESTAMP"
  rm -rf -- "$BACKUP_DIR"
else
  BACKUP_RESULT="$BACKUP_DIR"
fi
if [[ "$SKIP_DATABASE_BACKUP" == true ]]; then
  BACKUP_DESCRIPTION='Previous configuration (no database backup)'
else
  BACKUP_DESCRIPTION='Previous configuration and database backup'
fi

image_is_pinned() {
  case "$1" in
    *@sha256:*|*:sha-[0-9a-fA-F]*) return 0 ;;
    *) return 1 ;;
  esac
}

PINNED_IMAGE_SETTINGS=()
if image_is_pinned "$(env_value "$MERGED_ENV" METRICS_INGEST_IMAGE)"; then
  PINNED_IMAGE_SETTINGS+=(METRICS_INGEST_IMAGE)
fi
if [[ "$NEW_ENABLE_API" == true ]] && image_is_pinned "$(env_value "$MERGED_ENV" API_IMAGE)"; then
  PINNED_IMAGE_SETTINGS+=(API_IMAGE)
fi
# A pinned image stops the update before containers change, so a running API
# server (or the Analytics API of an older install) would keep its current
# tokens and database login.
RUNNING_API_SERVICE=''
if ((${#PINNED_IMAGE_SETTINGS[@]} > 0)); then
  RUNNING_API_SERVICE="$(docker compose ps --services --status running 2>/dev/null |
    awk '$0 == "avsm-api" || $0 == "analytics-api" { print; exit }')"
fi

# Pull with the validated new files before changing anything, so a missing or
# unreachable image stops the update while the running stack is untouched.
if ((${#PINNED_IMAGE_SETTINGS[@]} == 0)); then
  printf 'Pulling configured container images...\n'
  compose_file_arguments "$MERGED_ENV" "$STAGE_DIR" true
  docker compose \
    --env-file "$MERGED_ENV" \
    "${COMPOSE_FILE_ARGUMENTS[@]}" \
    pull || die "pulling the container images failed; no live files or containers were changed (backup: $BACKUP_RESULT)"
fi

UPDATE_START_TIME="$(date -u +'%Y-%m-%dT%H:%M:%SZ')"
UPDATE_STARTED=true
if ! record_lifecycle_event 'Update started' "$UPDATE_START_TIME"; then
  # Permit updates that recover a stopped database. Retry after the stack is
  # healthy, preserving the original start time in event_timestamp.
  UPDATE_MARKER_PENDING=true
  warn "update start marker deferred until PostgreSQL is available"
fi

# Each file is written next to its target and renamed over it. A rename never
# changes the file a running process has open, so this script keeps reading
# its own copy. update.sh is installed last.
install_stack_file() {
  local source_file="$1"
  local name="$2"
  local mode="$3"
  local temporary="$SCRIPT_DIR/.avsm-new.$name"
  (umask 077 && cp -- "$source_file" "$temporary")
  chmod "$mode" "$temporary"
  mv -f -- "$temporary" "$SCRIPT_DIR/$name"
}

printf 'Installing the validated stack files...\n'
for managed_file in "${MANAGED_FILES[@]}"; do
  case "$managed_file" in
    update.sh) ;;
    maintenance.sh) install_stack_file "$STAGE_DIR/$managed_file" "$managed_file" 755 ;;
    *) install_stack_file "$STAGE_DIR/$managed_file" "$managed_file" 644 ;;
  esac
done
install_stack_file "$MERGED_ENV" .env 600
install_stack_file "$STAGE_DIR/update.sh" update.sh 755

if ((${#PINNED_IMAGE_SETTINGS[@]} > 0)); then
  for pinned_setting in "${PINNED_IMAGE_SETTINGS[@]}"; do
    warn "$pinned_setting is pinned to an immutable digest or commit tag"
  done
  warn "stack files and .env were updated, but containers were not pulled or restarted"
  if [[ -n "$RUNNING_API_SERVICE" ]]; then
    warn "the running API server ($RUNNING_API_SERVICE) was not restarted: changes to ENABLE_API are NOT applied, so no access was revoked"
    warn "to revoke API access now without changing ingestion, run: docker compose stop $RUNNING_API_SERVICE"
  fi
  warn "review $SCRIPT_DIR/.env, select the intended image, and run this updater again (or run docker compose up -d --remove-orphans)"
  printf '%s: %s\n' "$BACKUP_DESCRIPTION" "$BACKUP_RESULT"
  UPDATE_OUTCOME='configuration updated; containers unchanged'
  exit 2
fi

# The API server starts only after its provisioning job, which builds indexes
# concurrently and can take several minutes on a large table (bounded by
# API_PROVISION_TIMEOUT). Allow that plus time for ingestion and the API to
# become healthy.
WAIT_TIMEOUT_SECONDS=120
if [[ "$NEW_ENABLE_API" == true ]]; then
  WAIT_TIMEOUT_SECONDS=$((API_PROVISION_SECONDS + 180))
  printf 'The API server is enabled; first-time database provisioning may take several minutes.\n'
fi

printf 'Starting the updated containers...\n'
# --remove-orphans removes containers of services that are no longer selected,
# such as the API server after ENABLE_API changes to false, and the Analytics
# API containers of installs from before it was renamed.
if ! (
  cd "$SCRIPT_DIR" &&
    docker compose up -d --remove-orphans --wait --wait-timeout "$WAIT_TIMEOUT_SECONDS" &&
    docker compose ps
); then
  warn "the container update did not complete"
  warn "$BACKUP_DESCRIPTION: $BACKUP_RESULT"
  exit 1
fi

printf 'Update complete.\n%s: %s\n' "$BACKUP_DESCRIPTION" "$BACKUP_RESULT"
}

main "$@"; exit "$?"
