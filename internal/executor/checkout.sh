# Fetches the pull request's head commit into $CODEREVIEW_CHECKOUT_DIR so
# the codereview CLI can look up call sites and definitions in other files
# (review.cross_file, git grep at the head commit), and then the base commit,
# where it looks for what the pull request deletes (issue #256). Best effort:
# it always exits 0. When the head can't be fetched it leaves an empty
# directory, so the review runs as it would without a checkout; when only the
# base can't, it keeps the head.
#
# Only git objects are fetched (git init + git fetch --depth 1 into a ref):
# nothing from the pull request is written as a file, so a codereview.yaml or
# hook in it can't take effect. The token travels in an Authorization header
# set through GIT_CONFIG_* variables (never argv) for these git commands only.
#
# Environment:
#   CODEREVIEW_CHECKOUT_DIR      where to fetch (created, emptied first)
#   CODEREVIEW_CHECKOUT_URL      the repository's HTTPS clone URL
#   CODEREVIEW_CHECKOUT_REFS     refs to try in order (space separated)
#   CODEREVIEW_CHECKOUT_BASE     the base commit's SHA ("" for none)
#   CODEREVIEW_CHECKOUT_AUTH     Authorization header value ("" for none)
#   CODEREVIEW_CHECKOUT_INSECURE 1 to skip TLS verification (the host's setting)
#   CODEREVIEW_CHECKOUT_MAX_KB   stop when .git (both commits) grows past this many KiB
#   CODEREVIEW_CHECKOUT_TIMEOUT  stop after this many seconds in all
dir="$CODEREVIEW_CHECKOUT_DIR"
log() { echo "checkout: $*" >&2; }

# The time limit is for all fetches together.
ticks=0

# fetch WHAT OTHERWISE REFSPEC fetches one commit. It returns 1 when git
# fails, and 2 when a limit stopped it (logged with WHAT and OTHERWISE).
fetch() {
	git -C "$dir" fetch -q --depth=1 --no-tags --no-recurse-submodules "$CODEREVIEW_CHECKOUT_URL" "$3" &
	pid=$!
	limit=$(( ${CODEREVIEW_CHECKOUT_TIMEOUT:-120} * 5 ))
	while kill -0 "$pid" 2>/dev/null; do
		sleep 0.2
		ticks=$((ticks + 1))
		if [ "$ticks" -ge "$limit" ]; then
			log "fetching $1 took longer than ${CODEREVIEW_CHECKOUT_TIMEOUT:-120}s; $2"
			kill "$pid" 2>/dev/null
			wait "$pid" 2>/dev/null
			return 2
		fi
		too_large "$1" "$2" && { kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; return 2; }
	done
	wait "$pid" || return 1
	too_large "$1" "$2" && return 2
	return 0
}

too_large() {
	kb=$(du -sk "$dir/.git" 2>/dev/null | cut -f1)
	if [ "${kb:-0}" -gt "${CODEREVIEW_CHECKOUT_MAX_KB:-524288}" ]; then
		log "with $1 the checkout is larger than ${CODEREVIEW_CHECKOUT_MAX_KB:-524288} KiB; $2"
		return 0
	fi
	return 1
}

# fetch_base adds the base commit, by its SHA. Its objects go to a directory
# of their own, which git reads as an alternate only once the fetch worked:
# a fetch that fails or is stopped is deleted and leaves the head as it was.
# The server sends only what the head doesn't have.
fetch_base() {
	base="$CODEREVIEW_CHECKOUT_BASE"
	mkdir -p "$dir/.git/base" "$dir/.git/objects/info" || return
	if (
		export GIT_OBJECT_DIRECTORY="$dir/.git/base" GIT_ALTERNATE_OBJECT_DIRECTORIES="$dir/.git/objects"
		fetch "the base commit" "reviewing with the head commit only" "$base"
	); then
		echo ../base >"$dir/.git/objects/info/alternates"
		log "fetched the base commit $base"
	else
		log "could not fetch the base commit $base"
		rm -rf "$dir/.git/base"
	fi
}

checkout() {
	rm -rf "$dir" && mkdir -p "$dir" || return 1
	if ! command -v git >/dev/null 2>&1; then
		log "git is not installed; reviewing without a checkout"
		return 1
	fi
	git init -q --template= "$dir" || return 1
	# Go reads SSL_CERT_FILE (instead of the system bundle) and SSL_CERT_DIR
	# (as well as it); git needs one file with all of them.
	if [ -n "$SSL_CERT_FILE" ] && [ -r "$SSL_CERT_FILE" ]; then
		export GIT_SSL_CAINFO="$SSL_CERT_FILE"
	elif [ -n "$SSL_CERT_DIR" ] && [ -r "$SSL_CERT_DIR/ca.crt" ]; then
		for f in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt; do
			if [ -r "$f" ]; then
				cat "$f"
				break
			fi
		done >"$dir/.git/ca.pem"
		cat "$SSL_CERT_DIR/ca.crt" >>"$dir/.git/ca.pem"
		export GIT_SSL_CAINFO="$dir/.git/ca.pem"
	fi
	if [ "$CODEREVIEW_CHECKOUT_INSECURE" = 1 ]; then
		export GIT_SSL_NO_VERIFY=1
	fi
	# No redirects: the header must reach the code host only. https only,
	# or http for an instance URL that is plain http.
	proto=https
	case "$CODEREVIEW_CHECKOUT_URL" in http://*) proto=http ;; esac
	export GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
		GIT_CONFIG_COUNT=4 \
		GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="${CODEREVIEW_CHECKOUT_AUTH:+Authorization: $CODEREVIEW_CHECKOUT_AUTH}" \
		GIT_CONFIG_KEY_1=http.followRedirects GIT_CONFIG_VALUE_1=false \
		GIT_CONFIG_KEY_2=protocol.allow GIT_CONFIG_VALUE_2=never \
		GIT_CONFIG_KEY_3=protocol.$proto.allow GIT_CONFIG_VALUE_3=always
	for ref in $CODEREVIEW_CHECKOUT_REFS; do
		fetch "$ref" "reviewing without a checkout" "+$ref:refs/codereview/head"
		case $? in
		0)
			log "fetched $ref ($(git -C "$dir" rev-parse --short refs/codereview/head 2>/dev/null))"
			[ -z "$CODEREVIEW_CHECKOUT_BASE" ] || fetch_base
			return 0
			;;
		2) return 1 ;;
		esac
		log "could not fetch $ref"
	done
	return 1
}

if [ -n "$dir" ] && [ -n "$CODEREVIEW_CHECKOUT_URL" ]; then
	if ! (checkout); then
		rm -rf "$dir"
		mkdir -p "$dir"
	fi
fi
