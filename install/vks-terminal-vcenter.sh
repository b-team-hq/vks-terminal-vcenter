#!/usr/bin/env bash
# vks-terminal-vcenter.sh: installs VKS Terminal for vCenter on a Supervisor and registers its
# vSphere Client plugin, or removes both. Run it as a vCenter administrator, from any machine that
# reaches vCenter and the Supervisor: macOS or Linux, with bash, curl, jq and openssl.
#
# The password is read from the terminal (or VCENTER_PASSWORD), passed to curl through file
# descriptors, never on a command line, and never written to disk. Every TLS connection is
# verified: vCenter with the system's CAs (or --cacert), the Supervisor with vCenter's trusted
# roots, and the plugin server with the certificate it published in its vSphere Namespace.
set -euo pipefail

SERVICE_ID=vks-terminal-vcenter.b-team-hq.github.io
EXTENSION_KEY=com.github.b-team-hq.vks-terminal-vcenter
NAMESPACE_PREFIX=svc-vks-terminal-vcenter-

usage() {
  cat <<'EOF'
Usage: vks-terminal-vcenter.sh COMMAND --vcenter HOST [options]

Commands:
  install    Add the Supervisor Service (--package FILE), install or upgrade it on the
             Supervisor, then register the vSphere Client plugin.
  register   Register (or update) the vSphere Client plugin of an installed service.
  status     Show the service, its address and the plugin's registration.
  uninstall  Unregister the plugin, delete the toolbox pods, uninstall the service from the
             Supervisor and delete the server's certificate; also deletes the service from
             vCenter unless --keep-service.

Options:
  --vcenter HOST           vCenter's name, as its certificate gives it (required)
  --package FILE           The Supervisor Service file of a release (install)
  --supervisor NAME|ID     The Supervisor, if vCenter has more than one
  --cacert FILE            CA certificates for vCenter, if the system does not trust it
  --vcenter-address ADDR   An address for the server to reach vCenter at, if the Supervisor's DNS
                           cannot resolve HOST
  --privilege PRIVILEGE    The vCenter privilege users need (default Namespaces.Manage)
  --toolbox-image IMAGE    The users' toolbox image (default: the package's)
  --keep-service           With uninstall: keep the service and its versions in vCenter

Environment: VCENTER_USER (default administrator@vsphere.local), VCENTER_PASSWORD (asked if unset).
EOF
}

die() { echo "vks-terminal-vcenter: $*" >&2; exit 1; }
info() { echo "==> $*" >&2; }
note() { echo "    $*" >&2; }

command=${1:-}
[ -n "$command" ] || { usage >&2; exit 2; }
shift
vc='' package='' supervisor='' cacert='' vc_address='' privilege='' toolbox_image='' keep_service=''
while [ $# -gt 0 ]; do
  case $1 in
    --vcenter) vc=${2:?}; shift 2 ;;
    --package) package=${2:?}; shift 2 ;;
    --supervisor) supervisor=${2:?}; shift 2 ;;
    --cacert) cacert=${2:?}; shift 2 ;;
    --vcenter-address) vc_address=${2:?}; shift 2 ;;
    --privilege) privilege=${2:?}; shift 2 ;;
    --toolbox-image) toolbox_image=${2:?}; shift 2 ;;
    --keep-service) keep_service=1; shift ;;
    -h | --help) usage; exit 0 ;;
    *) die "unknown option $1 (see --help)" ;;
  esac
done
case $command in
  install | register | status | uninstall) ;;
  -h | --help | help) usage; exit 0 ;;
  *) die "unknown command $command (see --help)" ;;
esac
[ -n "$vc" ] || die "--vcenter is required"
for c in curl jq openssl; do command -v "$c" >/dev/null || die "needs $c"; done
if [ "$command" = install ]; then
  [ -f "$package" ] || die "install needs --package FILE, the Supervisor Service file of a release"
fi
if [ -n "$cacert" ]; then
  [ -f "$cacert" ] || die "no file $cacert"
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

user=${VCENTER_USER:-administrator@vsphere.local}
password=${VCENTER_PASSWORD:-}
if [ -z "$password" ]; then
  [ -r /dev/tty ] || die "set VCENTER_PASSWORD, or run in a terminal"
  printf 'Password for %s at %s: ' "$user" "$vc" >/dev/tty
  IFS= read -rs password </dev/tty
  printf '\n' >/dev/tty
fi
[ -n "$password" ] || die "no password"

# curl's config syntax: a quoted value, with \ and " escaped.
quote() {
  local s=$1
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  printf '"%s"' "$s"
}
basic_auth() { printf 'user = %s\n' "$(quote "$user:$password")"; }
b64() { base64 | tr -d '\n'; }

# vcurl: curl to vCenter.
vcurl() {
  if [ -n "$cacert" ]; then
    curl -sS --max-time 120 --cacert "$cacert" "$@"
  else
    curl -sS --max-time 120 "$@"
  fi
}

# api METHOD PATH [JSON-FILE]: vCenter's REST API. Prints the body; fails on an answer other than
# 2xx, leaving the HTTP code in $work/code.
api() {
  local method=$1 path=$2 data=${3:-} code
  local args=(-o "$work/body" -w '%{http_code}' -X "$method" -H 'Content-Type: application/json')
  [ -z "$data" ] || args+=(--data-binary "@$data")
  code=$(vcurl "${args[@]}" -K <(printf 'header = "vmware-api-session-id: %s"\n' "$session") "https://$vc/api$path") ||
    die "could not reach vCenter at $vc"
  echo "$code" >"$work/code"
  cat "$work/body"
  case $code in 2*) ;; *) return 1 ;; esac
}
code() { cat "$work/code"; }

# vim METHOD [JSON]: ExtensionManager, over VI/JSON.
vim() {
  local code
  code=$(vcurl -o "$work/vim" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
    -K <(printf 'header = "vmware-api-session-id: %s"\n' "$vim_session") --data-binary "${2:-{\}}" \
    "https://$vc/sdk/vim25/$VIM/ExtensionManager/ExtensionManager/$1") || die "could not reach vCenter at $vc"
  case $code in 2*) cat "$work/vim" ;; *) die "vCenter $1: HTTP $code $(head -c 300 "$work/vim")" ;; esac
}

login() {
  info "Signing in to vCenter $vc as $user"
  # VI/JSON at vCenter's own API release: older releases lack ExtensionServerInfo.serverCertificate.
  VIM=$(vcurl "https://$vc/sdk/vimServiceVersions.xml" | grep -o '<version>[0-9.]*</version>' | head -1 | sed 's/<[^>]*>//g') ||
    die "could not reach vCenter at $vc (check the name and its certificate (--cacert))"
  [ -n "$VIM" ] || die "vCenter at $vc did not give its API release"
  session=$(vcurl -X POST -K <(basic_auth) "https://$vc/api/session" | jq -r 'strings') ||
    die "could not sign in to vCenter at $vc (check the name, its certificate (--cacert) and the password)"
  [ -n "$session" ] || die "vCenter refused the user name or password"
  local headers=$work/vim-headers
  printf '%s' "$password" | jq -Rs --arg u "$user" '{userName: $u, password: .}' |
    vcurl -o /dev/null -D "$headers" -X POST -H 'Content-Type: application/json' --data-binary @- \
      "https://$vc/sdk/vim25/$VIM/SessionManager/SessionManager/Login" || die "vCenter VI/JSON sign-in failed"
  vim_session=$(awk -F': ' 'tolower($1) == "vmware-api-session-id" {print $2}' "$headers" | tr -d '\r')
  [ -n "$vim_session" ] || die "vCenter VI/JSON sign-in returned no session"
  trap 'logout; rm -rf "$work"' EXIT
}

logout() {
  [ -z "${vim_session:-}" ] || vcurl -o /dev/null -X POST -K <(printf 'header = "vmware-api-session-id: %s"\n' "$vim_session") \
    "https://$vc/sdk/vim25/$VIM/SessionManager/SessionManager/Logout" || true
  [ -z "${session:-}" ] || vcurl -o /dev/null -X DELETE -K <(printf 'header = "vmware-api-session-id: %s"\n' "$session") \
    "https://$vc/api/session" || true
}

# find_supervisor: sets sup (its ID) and endpoint (its API endpoint).
find_supervisor() {
  local all
  all=$(api GET /vcenter/namespace-management/supervisors/summaries) || die "vCenter lists no Supervisors: $(head -c 300 "$work/body")"
  local matches
  matches=$(echo "$all" | jq -c --arg s "$supervisor" '[.items[] | select($s == "" or .supervisor == $s or .info.name == $s)]')
  case $(echo "$matches" | jq length) in
    1) ;;
    0) die "no Supervisor ${supervisor:+named $supervisor }in vCenter" ;;
    *) die "vCenter has several Supervisors: choose one with --supervisor ($(echo "$matches" | jq -r '[.[].info.name] | join(", ")'))" ;;
  esac
  sup=$(echo "$matches" | jq -r '.[0].supervisor')
  endpoint=$(echo "$matches" | jq -r '.[0].info.APIEndpoint // empty')
  [ -n "$endpoint" ] || die "Supervisor $sup has no API endpoint yet"
  note "Supervisor $(echo "$matches" | jq -r '.[0].info.name') ($sup), API endpoint $endpoint"
}

# roots: vCenter's trusted root certificates, which verify the Supervisor's API endpoint.
roots() {
  local chain
  : >"$work/roots.pem"
  for chain in $(api GET /vcenter/certificate-management/vcenter/trusted-root-chains | jq -r '.[].chain'); do
    api GET "/vcenter/certificate-management/vcenter/trusted-root-chains/$chain" | jq -r '.cert_chain.cert_chain[]' >>"$work/roots.pem"
  done
  grep -q 'BEGIN CERTIFICATE' "$work/roots.pem" || die "vCenter returned no trusted root certificates"
}

# supervisor_login: the administrator's Supervisor token, for its Kubernetes API (proxied on the
# endpoint's port 443, which vCenter's roots verify).
supervisor_login() {
  local answer
  answer=$(curl -sS --max-time 60 --cacert "$work/roots.pem" -X POST -K <(basic_auth) "https://$endpoint/wcp/login") ||
    die "could not reach the Supervisor at $endpoint, or vCenter's roots do not verify it"
  sv_token=$(echo "$answer" | jq -r '.session_id // empty' 2>/dev/null)
  [ -n "$sv_token" ] || die "the Supervisor refused the sign-in of $user"
}

# k PATH: GET from the Supervisor's Kubernetes API, as the administrator.
k() {
  curl -sS --max-time 60 --cacert "$work/roots.pem" -K <(printf 'header = "Authorization: Bearer %s"\n' "$sv_token") \
    -H 'Accept: application/json' "https://$endpoint$1"
}

# kdelete PATH: DELETE in the Supervisor's Kubernetes API, as the administrator; a 404 is fine.
kdelete() {
  local code
  code=$(curl -sS --max-time 60 --cacert "$work/roots.pem" -o "$work/kdel" -w '%{http_code}' -X DELETE \
    -K <(printf 'header = "Authorization: Bearer %s"\n' "$sv_token") "https://$endpoint$1") || code=000
  case $code in 2* | 404) ;; *) note "could not delete $1: HTTP $code $(head -c 200 "$work/kdel")" ;; esac
}

# delete_toolboxes NS: deletes the toolbox pods in NS.
delete_toolboxes() {
  local pod
  for pod in $(k "/api/v1/namespaces/$1/pods?labelSelector=app.kubernetes.io%2Fname%3Dvks-terminal-vcenter-toolbox" | jq -r '.items[]?.metadata.name'); do
    kdelete "/api/v1/namespaces/$1/pods/$pod"
  done
}

service_namespace() {
  k /api/v1/namespaces | jq -r --arg p "$NAMESPACE_PREFIX" '[.items[].metadata.name | select(startswith($p))] | first // empty'
}

package_version() {
  grep -v '^---$' "$package" | jq -rs '.[] | select(.kind == "Package") | .spec.version' | head -1
}

add_service() {
  local version=$1 content
  content=$(b64 <"$package")
  if api GET "/vcenter/namespace-management/supervisor-services/$SERVICE_ID" >/dev/null; then
    if api GET "/vcenter/namespace-management/supervisor-services/$SERVICE_ID/versions/$version" >/dev/null; then
      note "vCenter has version $version of the service"
      return
    fi
    info "Adding version $version of the service to vCenter"
    jq -n --arg c "$content" '{carvel_spec: {content: $c}}' >"$work/req"
    api POST "/vcenter/namespace-management/supervisor-services/$SERVICE_ID/versions" "$work/req" >/dev/null ||
      die "vCenter refused the version: $(head -c 500 "$work/body")"
  else
    [ "$(code)" = 404 ] || die "reading the service from vCenter: HTTP $(code) $(head -c 300 "$work/body")"
    info "Adding the service to vCenter, version $version"
    jq -n --arg c "$content" '{carvel_spec: {version_spec: {content: $c}}}' >"$work/req"
    api POST /vcenter/namespace-management/supervisor-services "$work/req" >/dev/null ||
      die "vCenter refused the service: $(head -c 500 "$work/body")"
  fi
}

# service_config: the service's values (JSON is YAML), base64.
service_config() {
  local ca
  ca=$(cat "$work/roots.pem")
  jq -n --arg host "$vc" --arg address "$vc_address" --arg ca "$ca" --arg endpoint "$endpoint" \
    --arg privilege "$privilege" --arg image "$toolbox_image" '{
      vcenter: {host: $host, address: $address, caBundle: $ca},
      supervisor: {endpoint: $endpoint}
    }
    + (if $privilege != "" then {requiredPrivilege: $privilege} else {} end)
    + (if $image != "" then {toolboxImage: $image} else {} end)' | b64
}

install_service() {
  local version=$1 config path try
  config=$(service_config)
  path=/vcenter/namespace-management/supervisors/$sup/supervisor-services
  note "VKS Terminal for vCenter is not signed by Broadcom: it is installed as an unverified Supervisor Service."
  if api GET "$path/$SERVICE_ID" >/dev/null; then
    info "Upgrading the service on the Supervisor to $version"
    jq -n --arg v "$version" --arg c "$config" '{version: $v, yaml_service_config: $c, accept_unverified_service: true}' >"$work/req"
    # A version just added may not have its signature check recorded yet.
    for try in 1 2 3 4 5 6 7 8 9; do
      api PUT "$path/$SERVICE_ID" "$work/req" >/dev/null && return
      grep -q 'signature verification' "$work/body" || break
      note "vCenter is still checking the new version (try $try); waiting 20 s"
      sleep 20
    done
    if grep -q 'not compatible' "$work/body"; then
      die "vCenter refused the upgrade to $version: it upgrades only to a newer version than the installed one" \
        "(a pre-release, such as 1.2.0-rc.1, is older than 1.2.0). Uninstall first to go back to an older version."
    fi
    die "vCenter refused the upgrade: $(head -c 500 "$work/body")"
  fi
  [ "$(code)" = 404 ] || die "reading the service on the Supervisor: HTTP $(code) $(head -c 300 "$work/body")"
  info "Installing the service on the Supervisor"
  jq -n --arg s "$SERVICE_ID" --arg v "$version" --arg c "$config" \
    '{supervisor_service: $s, version: $v, yaml_service_config: $c, accept_unverified_service: true}' >"$work/req"
  for try in 1 2 3 4 5 6 7 8 9; do
    api POST "$path" "$work/req" >/dev/null && return
    grep -q 'signature verification' "$work/body" || break
    note "vCenter is still checking the service (try $try); waiting 20 s"
    sleep 20
  done
  die "vCenter refused the install: $(head -c 500 "$work/body")"
}

wait_configured() {
  local version=$1 state
  info "Waiting for the Supervisor to configure the service"
  for _ in $(seq 1 90); do
    state=$(api GET "/vcenter/namespace-management/supervisors/$sup/supervisor-services/$SERVICE_ID" |
      jq -r '"\(.config_status) \(.current_version // "")"') || true
    case $state in
      "CONFIGURED $version") note "configured"; return ;;
      ERROR*) die "the Supervisor could not configure the service: $(jq -c '.messages' "$work/body")" ;;
    esac
    sleep 10
  done
  die "the service is not configured after 15 minutes ($state)"
}

# plugin_server: sets ns, address (the plugin server's IP) and $work/server.pem (its certificate,
# as it published it in its vSphere Namespace).
plugin_server() {
  info "Finding the plugin server"
  for _ in $(seq 1 60); do
    ns=$(service_namespace)
    if [ -n "$ns" ]; then
      address=$(k "/api/v1/namespaces/$ns/services/vks-terminal-vcenter" | jq -r '.status.loadBalancer.ingress[0].ip // .status.loadBalancer.ingress[0].hostname // empty')
      k "/api/v1/namespaces/$ns/configmaps/vks-terminal-vcenter-certificate" | jq -r '.data["tls.crt"] // empty' >"$work/server.pem"
      [ -z "$address" ] || ! grep -q 'BEGIN CERTIFICATE' "$work/server.pem" || break
    fi
    sleep 10
  done
  [ -n "$ns" ] || die "the service has no vSphere Namespace ($NAMESPACE_PREFIX…) on the Supervisor"
  [ -n "${address:-}" ] || die "Service vks-terminal-vcenter in $ns has no load balancer address after 10 minutes"
  grep -q 'BEGIN CERTIFICATE' "$work/server.pem" || die "the server in $ns has not published its certificate (is it running?)"
  note "vSphere Namespace $ns, address $address, certificate $(openssl x509 -in "$work/server.pem" -noout -fingerprint -sha256 | cut -d= -f2)"
}

# check_server: the plugin server answers with the certificate it published.
check_server() {
  local pin manifest
  pin=$(openssl x509 -in "$work/server.pem" -pubkey -noout | openssl pkey -pubin -outform der | openssl dgst -sha256 -binary | base64)
  manifest=$(curl -sS --max-time 30 -k --pinnedpubkey "sha256//$pin" "https://$address/plugin.json") ||
    die "https://$address/plugin.json did not answer with the server's certificate"
  echo "$manifest" | jq -e '.manifestVersion' >/dev/null || die "https://$address/plugin.json is not a plugin manifest"
}

extension() {
  vim FindExtension "$(jq -nc --arg k "$EXTENSION_KEY" '{extensionKey: $k}')"
}

register() {
  local version method body url now
  # The vSphere Client deploys only plugins with a numeric version: a pre-release, such as
  # 1.2.0-rc.1, registers as 1.2.0.
  version=${1%%[-+]*}
  case $version in
    [0-9]*.[0-9]*.[0-9]*) ;;
    *) die "cannot make a plugin version of $1" ;;
  esac
  url=https://$address/plugin.json
  if [ "$(extension)" != null ] && [ -n "$(cat "$work/vim")" ]; then method=UpdateExtension; else method=RegisterExtension; fi
  info "Registering the vSphere Client plugin ($method), version $version, at $url"
  now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  body=$(jq -nc --arg k "$EXTENSION_KEY" --arg v "$version" --arg u "$url" --rawfile c "$work/server.pem" --arg t "$now" '
    {_typeName: "Description", label: "VKS Terminal", summary: "A terminal with kubectl and k9s, acting as the signed-in vSphere administrator"} as $d |
    {extension: {
      _typeName: "Extension", key: $k, version: $v, description: $d, company: "VKS Terminal",
      lastHeartbeatTime: $t, shownInSolutionManager: false,
      client: [{_typeName: "ExtensionClientInfo", version: $v, description: $d, company: "VKS Terminal",
                type: "vsphere-client-remote", url: $u}],
      server: [{_typeName: "ExtensionServerInfo", url: $u, description: $d, company: "VKS Terminal",
                type: "HTTPS", adminEmail: ["noreply@github.com"], serverCertificate: $c}]}}')
  vim "$method" "$body" >/dev/null
  note "registered: reload the vSphere Client; VKS Terminal is in its main menu"
}

case $command in
  install)
    version=$(package_version)
    [ -n "$version" ] || die "$package is not a Supervisor Service file (no Package in it)"
    login
    find_supervisor
    roots
    add_service "$version"
    install_service "$version"
    wait_configured "$version"
    supervisor_login
    plugin_server
    check_server
    register "$version"
    ;;
  register)
    login
    find_supervisor
    roots
    supervisor_login
    version=$(api GET "/vcenter/namespace-management/supervisors/$sup/supervisor-services/$SERVICE_ID" | jq -r '.current_version // empty') ||
      die "the service is not installed on the Supervisor"
    plugin_server
    check_server
    register "$version"
    ;;
  status)
    login
    find_supervisor
    roots
    if api GET "/vcenter/namespace-management/supervisors/$sup/supervisor-services/$SERVICE_ID" >"$work/svc"; then
      info "Service: $(jq -r '"\(.config_status), version \(.current_version // "?")"' "$work/svc")"
      supervisor_login
      ns=$(service_namespace)
      [ -z "$ns" ] || note "vSphere Namespace $ns, address $(k "/api/v1/namespaces/$ns/services/vks-terminal-vcenter" | jq -r '.status.loadBalancer.ingress[0].ip // "none"')"
    else
      info "Service: not installed on this Supervisor"
    fi
    info "Plugin: $(extension | jq -r 'if . == null then "not registered" else "registered, version \(.version), \(.client[0].url)" end')"
    ;;
  uninstall)
    login
    find_supervisor
    roots
    supervisor_login
    ns=$(service_namespace)
    if [ "$(extension)" != null ]; then
      info "Unregistering the vSphere Client plugin"
      vim UnregisterExtension "$(jq -nc --arg k "$EXTENSION_KEY" '{extensionKey: $k}')" >/dev/null
    fi
    path=/vcenter/namespace-management/supervisors/$sup/supervisor-services/$SERVICE_ID
    if api GET "$path" >/dev/null; then
      if [ -n "$ns" ]; then
        info "Deleting the toolbox pods in $ns"
        delete_toolboxes "$ns"
      fi
      info "Uninstalling the service from the Supervisor"
      api DELETE "$path" >/dev/null || die "vCenter refused the uninstall: $(head -c 300 "$work/body")"
      for _ in $(seq 1 90); do
        api GET "$path" >/dev/null || break
        sleep 10
      done
      ! api GET "$path" >/dev/null || die "the service is still on the Supervisor after 15 minutes"
    fi
    if [ -n "$ns" ]; then
      # The Supervisor keeps the service's vSphere Namespace; the server's own objects go.
      info "Deleting the server's certificate and key from $ns"
      delete_toolboxes "$ns"
      kdelete "/api/v1/namespaces/$ns/secrets/vks-terminal-vcenter-tls"
      kdelete "/api/v1/namespaces/$ns/configmaps/vks-terminal-vcenter-certificate"
    fi
    if [ -z "$keep_service" ] && api GET "/vcenter/namespace-management/supervisor-services/$SERVICE_ID" >/dev/null; then
      info "Deleting the service from vCenter"
      for v in $(api GET "/vcenter/namespace-management/supervisor-services/$SERVICE_ID/versions" | jq -r '.[].version'); do
        api PATCH "/vcenter/namespace-management/supervisor-services/$SERVICE_ID/versions/$v?action=deactivate" >/dev/null || true
        api DELETE "/vcenter/namespace-management/supervisor-services/$SERVICE_ID/versions/$v" >/dev/null ||
          die "vCenter refused to delete version $v: $(head -c 300 "$work/body")"
      done
      api PATCH "/vcenter/namespace-management/supervisor-services/$SERVICE_ID?action=deactivate" >/dev/null || true
      api DELETE "/vcenter/namespace-management/supervisor-services/$SERVICE_ID" >/dev/null ||
        die "vCenter refused to delete the service: $(head -c 300 "$work/body")"
    fi
    info "Removed"
    ;;
esac
