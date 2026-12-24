#!/usr/bin/env bash
# usage: test/run.sh [small|medium|large]
#   small   go tests and client-only checks, no daemon needed
#   medium  small + ls/rm/plumbing against the running daemon, using null deploys
#   large   medium + stress: hundreds of null deploys, 3-digit indexes, parallel plumbing
#
# The daemon must run the same build for medium and large. Every deploy the
# suite makes is a null deploy under a throwaway localname, removed on exit.
# Running it renumbers dgett ls and cancels any pending dgett rm N.

set -u
tier=${1:-medium}
case $tier in small | medium | large) ;; *)
	echo "usage: $0 [small|medium|large]" >&2
	exit 2
	;;
esac

repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
D=${DGETT:-$work/dgett}
T=zt$$
pass=0
fail=0
failed=()

green=$'\033[32m' red=$'\033[1;31m' dim=$'\033[2m' off=$'\033[0m'

strip() { sed -E 's/\x1b\[[0-9;]*m//g; s/\x1b\]8;[^\x07\x1b]*(\x07|\x1b\\)//g'; }

# run CMD... runs a command with stdin from /dev/null, in a folder outside
# any git repo, and sets OUT (raw), P (no colors) and CODE.
run() {
	OUT=$(cd "$work" && "$@" 2>&1 </dev/null)
	CODE=$?
	P=$(printf '%s' "$OUT" | strip)
}
# runin DIR CMD... is run in DIR.
runin() {
	local dir=$1
	shift
	OUT=$(cd "$dir" && "$@" 2>&1 </dev/null)
	CODE=$?
	P=$(printf '%s' "$OUT" | strip)
}
# feed INPUT CMD... is run with INPUT on stdin.
feed() {
	local input=$1
	shift
	OUT=$(cd "$work" && printf '%b' "$input" | "$@" 2>&1)
	CODE=$?
	P=$(printf '%s' "$OUT" | strip)
}

# tv NAME prints the color of a let in dgett.tux. tm KEY [name=value]...
# prints a dgett.tux message as dgett shows it; a name given twice is a list.
tv() { (cd "$work" && echo "ux-variable $1" | "$D"); }
tm() {
	local line="ux-message $1" a v
	shift
	for a; do
		v=${a#*=}
		v=${v//\\/\\\\}
		v=${v//\"/\\\"}
		v=${v//$'\n'/\\n}
		v=${v//$'\t'/\\t}
		v=${v//$'\033'/\\x1b}
		line+=" ${a%%=*}=\"$v\""
	done
	(cd "$work" && printf '%s\n' "$line" | "$D")
}
# says KEY [name=value]... checks the output holds that message; is checks
# the output is exactly it; ends checks the output ends with it.
# A key or value tm rejects stops the suite, so "! says" can't pass by typo.
msgof() { tm "$@" || { printf '\n%sux-message %s failed%s\n' "$red" "$*" "$off" >&2; exit 1; }; }
says() { local m; m=$(msgof "$@") || exit 1; [[ $OUT == *"$m"* ]]; }
is() { local m; m=$(msgof "$@") || exit 1; [[ $OUT == "$m" ]]; }
ends() { local m; m=$(msgof "$@") || exit 1; [[ $OUT == *"$m" ]]; }

ok() {
	pass=$((pass + 1))
	printf '%s.%s' "$green" "$off"
}
bad() {
	fail=$((fail + 1))
	failed+=("$1")
	printf '\n%sFAIL%s %s\n' "$red" "$off" "$1"
	printf '%s' "$P" | sed 's/^/     | /'
	echo
}
check() { if eval "$2"; then ok; else bad "$1"; fi; }
has() { [[ $P == *"$1"* ]]; }
raw() { [[ $OUT == *"$1"* ]]; }
lacks() { [[ $P != *"$1"* ]]; }
code() { [[ $CODE == "$1" ]]; }
last() { [[ $(printf '%s' "$P" | tail -n1) == "$1" ]]; }

section() { printf '\n%s%s%s ' "$dim" "$1" "$off"; }

# rows prints "index branch commit" for the suite's deploys, renumbering ls.
# fields() splits ls box rows on │ and trims each field.
fields() { awk -F'│' '{ for (i = 2; i < NF; i++) { gsub(/^ +| +$/, "", $i); printf "%s%s", $i, (i < NF - 1 ? "\t" : "\n") } }'; }
rows() { (cd "$work" && "$D" ls 2>/dev/null) | strip | fields | awk -F'\t' -v n="$T" '$2 == n { print $1, $3, $4 }'; }
count() { rows | grep -c "${1:-}" ; }
commits() { rows | awk -v b="$1" '$2 == b { print $3 }'; }
index_of() { rows | awk -v c="$1" '$3 == c { print $1 }'; }

cleanup() {
	local targets
	targets=$(rows | awk -v n="$T" '{ print n ":" $2 ":*" }' | sort -u)
	if [[ -n $targets ]]; then
		(cd "$work" && "$D" rm $targets >/dev/null 2>&1)
	fi
	rm -rf "$work"
}

if [[ -z ${DGETT:-} ]]; then
	(cd "$repo" && go build -o "$D" .) || exit 1
fi

# small: go tests and the client alone

section "go test"
gt=$(cd "$repo" && go test -vet=off ./... 2>&1)
if [[ $? == 0 ]]; then ok; else
	P=$gt
	bad "go test -vet=off ./..."
fi

section "client"
feed 'help\n' "$D"
check "plumbing help" 'code 0 && is plumbing.usage'
feed 'bogus x\n' "$D"
check "unknown plumbing command" 'code 2 && is plumbing.unknown cmd="bogus x"'
feed 'ntfy\n' "$D"
check "ntfy without a command" 'code 2 && is plumbing.ntfy_alone'
feed 'null onlyname\n' "$D"
check "null with one argument" 'code 2 && is plumbing.unknown cmd="null onlyname"'
feed 'null a b c\n' "$D"
check "null with three arguments" 'code 2 && is plumbing.unknown cmd="null a b c"'
feed 'ux-variable ls.running\n' "$D"
check "ux-variable" 'code 0 && [[ $OUT == $'"'"'\033'"'"'\[*m ]]'
feed 'ux-variable nope\n' "$D"
check "ux-variable of a missing let" 'code 1 && is plumbing.no_ux_variable name=nope'
feed 'ux-message rm.no_index n=7\n' "$D"
check "ux-message fills in values" 'code 0 && has "#7" && lacks "{n}"'
feed 'ux-message nope\n' "$D"
check "ux-message of a missing message" 'code 1 && is plumbing.no_ux_message key=nope'
feed 'ux-message rm.no_index n\n' "$D"
check "ux-message needs name=value" 'code 1 && is plumbing.bad_ux_pair pair=n'
feed 'ux-message rm.ambiguous arg=x n=2 targets="a b" targets=c\n' "$D"
check "ux-message quoted values and lists" 'code 0 && has "dgett rm a b"$'"'"'\n'"'"'"dgett rm c"'
feed '\n\n  \n' "$D"
check "blank stdin is not plumbing" 'lacks "plumbing"'
feed '' "$D"
check "empty stdin is not plumbing" 'lacks "plumbing"'
run "$D" -h
check "help" 'code 0 && is usage caddy_dir=/etc/caddy/dgett caddyfile=/etc/caddy/Caddyfile global="~/.config/dgett/config.toml"'
run "$D" config.toml
check "global config template" 'code 0 && [[ $OUT == "$(<"$repo/templates/config.toml")" ]]'
run "$D" rm
check "rm with no arguments" 'code 2 && is rm.usage'
run "$D" 1
check "dgett N suggests rm" 'code 2 && says unknown_command cmd=1 && says unknown_command.rm args=1'
run "$D" 1 2 30
check "dgett N N N suggests rm" 'code 2 && says unknown_command.rm args="1 2 30"'
run "$D" 1 abc
check "dgett N word is not an index" '! says unknown_command.rm args="1 abc"'
run "$D" 1000
check "4 digits is not an index" '! says unknown_command.rm args=1000'
run "$D" sh -c 'exit 3'
check "a program in the foreground suggests &" 'code 2 && says unknown_command cmd=sh && says unknown_command.bg cmd=sh pipe= args="sh -c '"'"'exit 3'"'"'"'
feed 'ntfy\n' "$D" sh -c 'exit 3'
check "the & hint keeps piped stdin" 'code 2 && says unknown_command.bg cmd=sh pipe="echo ntfy | " args="sh -c '"'"'exit 3'"'"'"'
feed 'ntfy\n\nntfy  x\n' "$D" sh -c 'exit 3'
check "the & hint keeps several piped lines" 'code 2 && says unknown_command.bg cmd=sh pipe="printf '"'"'%s\\n'"'"' ntfy '"'"'ntfy  x'"'"' | " args="sh -c '"'"'exit 3'"'"'"'
run "$D" log
check "log without an index prints usage" 'code 2 && says log.usage'
run "$D" log abc
check "log needs an ls index" 'code 2 && says log.usage'

section "remotes"
template=$(cd "$repo" && sed -n '/^const configTemplate = `/,/^`/p' dgett.go | sed '1s/.*`//; $d')$'\n'
# after the go build and go test, which read their own settings from here
export XDG_CONFIG_HOME=$work/config
cfg=$XDG_CONFIG_HOME/dgett/config.toml
repo_t=$work/repo
mkdir -p "$(dirname "$cfg")" "$repo_t"
git -C "$repo_t" init -q
run "$D"
check "deploy outside a repo" 'code 1 && is no_repo'
echo 'notify = "ntfy.sh/x"' >"$cfg"
run "$D" foo
check "notify must be an http(s) URL" 'code 1 && says config.bad_notify file=$cfg url=ntfy.sh/x'
rm "$cfg"
check "no raw git error" 'lacks "fatal:" && lacks "exit status"'
runin "$repo_t" "$D"
check "deploy without .dgett" 'code 1 && says config.missing && says config.example template="$template"'
run "$D" foo
check "unknown command, no remotes anywhere" 'code 2 && says unknown_command cmd=foo && says remote.unknown cmd=foo && says remote.none global=$cfg && says remote.add_global table="remotes = { foo = \"user@host\" }" global=$cfg'
for sub in ls "rm 1" x.env -h full.dgett; do
	run "$D" 256 $sub
	check "dgett <new remote> $sub suggests a global remote" 'code 2 && says remote.unknown_args name=256 && says remote.add_global table="remotes = { 256 = \"user@host\" }" global=$cfg && ! says unknown_command cmd=256 && ! says remote.unknown cmd=256'
done
run "$D" 256 bogus
check "dgett <word> <non-command> is still an unknown command" 'code 2 && says unknown_command cmd=256 && ! says remote.unknown_args name=256'
printf 'remotes = { 256 = "ben@ssh.example", pi = "ben@pi.local" }\n' >"$cfg"
run "$D" foo
check "global remotes listed outside a repo" 'code 2 && says remote.unknown cmd=foo && says remote.list name=256 name=pi target=ben@ssh.example target=ben@pi.local file=$cfg file=$cfg mark= mark='
check "add hint for the global file" 'says remote.add_global table="remotes = { 256 = \"ben@ssh.example\", pi = \"ben@pi.local\", foo = \"user@host\" }" global=$cfg'
run "$D" p
check "close match outside a repo" 'code 2 && says remote.did_you_mean names=pi close=pi'
run "$D" 25 ls
check "close remote with a command" 'code 2 && says remote.unknown_args name=25 && says remote.did_you_mean_args names=256 close=256 pipe= rest=ls cmd=ls'
feed 'ntfy\n' "$D" 25 rm 'a b'
check "close remote hint keeps piped stdin and quotes args" 'code 2 && says remote.did_you_mean_args names=256 close=256 pipe="echo ntfy | " rest="rm '"'"'a b'"'"'" cmd=rm'
check "close remote lists remotes and the global add hint" 'says remote.list name=256 name=pi target=ben@ssh.example target=ben@pi.local file=$cfg file=$cfg mark= mark= && says remote.add_global table="remotes = { 256 = \"ben@ssh.example\", pi = \"ben@pi.local\", 25 = \"user@host\" }" global=$cfg'
printf 'run = "true"\nremotes = { x = "a@b" }\n' >"$repo_t/.dgett"
runin "$repo_t" "$D" zz
check "global and .dgett remotes merged" 'code 2 && says remote.list name=256 name=pi name=x target=ben@ssh.example target=ben@pi.local target=a@b file=$cfg file=$cfg file=$repo_t/.dgett mark= mark= mark='
check "add hints for both files" 'says remote.add_local table="remotes = { x = \"a@b\", zz = \"user@host\" }" && says remote.add_global table="remotes = { 256 = \"ben@ssh.example\", pi = \"ben@pi.local\", zz = \"user@host\" }" global=$cfg'
runin "$repo_t" "$D" zz ls
check "in a repo a remote command suggests only the global file" 'code 2 && says remote.unknown_args name=zz && ! says remote.add_local table="remotes = { x = \"a@b\", zz = \"user@host\" }" && says remote.add_global table="remotes = { 256 = \"ben@ssh.example\", pi = \"ben@pi.local\", zz = \"user@host\" }" global=$cfg'
printf 'run = "true"\nremotes = { 256 = "ben@ssh.example" }\n' >"$repo_t/.dgett"
runin "$repo_t" "$D" zz
check "a matching duplicate is listed once" 'code 2 && says remote.list name=256 name=pi target=ben@ssh.example target=ben@pi.local file=$cfg file=$cfg mark= mark='
printf 'run = "true"\nremotes = { 256 = "ben@old.example" }\n' >"$repo_t/.dgett"
runin "$repo_t" "$D" 256 ls
conflict() { is remote.conflict name=256 global_target=ben@ssh.example global_file=$cfg global_entry="remotes = { 256 = \"ben@ssh.example\" }" local_target=ben@old.example local_file=$repo_t/.dgett local_entry="remotes = { 256 = \"ben@old.example\" }"; }
check "conflict refuses" 'code 1 && conflict'
runin "$repo_t" "$D" 256
check "conflict refuses a deploy too" 'code 1 && conflict'
runin "$repo_t" "$D" 256 NOT_AN_APP.env --copy
check "conflict refuses an env copy" 'code 1 && conflict'
runin "$repo_t" "$D" zz
conflicted=$(msgof remote.list.conflict)
check "conflict listed with both files" 'code 2 && says remote.list name=256 name=256 name=pi target=ben@ssh.example target=ben@old.example target=ben@pi.local file=$cfg file=$repo_t/.dgett file=$cfg mark="$conflicted" mark="$conflicted" mark='
runin "$repo_t" "$D" pi NOT_AN_APP.env --copy
check "other remotes still work with a conflict present" '! conflict'
rm "$repo_t/.dgett"
printf 'bogus = 1\n' >"$cfg"
run "$D" zz
check "unknown key in the global config" 'code 1 && is config.unknown_key file=$cfg key=bogus'
printf 'remotes = [\n' >"$cfg"
run "$D" zz
check "broken global config" 'code 1 && has "$cfg:" && has "line 1"'
run "$D" -h
check "a broken global config only fails remote lookups" 'code 0'
printf 'remotes = { ls = "a@b" }\n' >"$cfg"
run "$D" zz
check "reserved remote name in the global config" 'code 1 && is config.bad_remote_name file=$cfg name=ls'
printf 'run = "true"\nremotes = { 256 = "a@b" }\n' >"$repo_t/.dgett"
printf 'run = [\n' >>"$repo_t/.dgett"
rm "$cfg"
runin "$repo_t" "$D" zz
check "broken .dgett named" 'code 1 && has ".dgett:"'
run "$D" ls
check "ls works outside a repo" 'lacks "git repo" && lacks "fatal:"'
printf 'remotes = { 256 = "user@host" }\n' >"$cfg"
for sub in ls NOT_AN_APP.env; do
	run "$D" 256 $sub
	check "placeholder target refused ($sub)" 'code 1 && says remote.placeholder name=256 file=$cfg target=user@host && has "      1 | remotes = { 256 = \"user@host\" }" && has "^^^^^^^^^^^" && lacks "ssh:"'
done
run "$D" 256
check "placeholder target refused (deploy)" 'code 1 && says remote.placeholder name=256 file=$cfg target=user@host'
printf '# remotes\nremotes = { pi = "ben@pi.local", 256 = "ben@nowhere.invalid" }\n' >"$cfg"
run timeout 20 "$D" 256 ls
check "unreachable remote points at the config" 'code 255 && has "ssh:" && says remote.unreachable name=256 file=$cfg && has "      2 | remotes = { pi = \"ben@pi.local\", 256 = \"ben@nowhere.invalid\" }" && has "^^^^^^^^^^^^^^^^^^^^^"'
rm -rf "$repo_t" "$cfg"

if [[ $tier == small ]]; then
	rm -rf "$work"
	printf '\n\n%d passed, %d failed\n' "$pass" "$fail"
	((fail == 0))
	exit
fi

# medium: the daemon, with null deploys

trap cleanup EXIT
if [[ ! -S /run/dgett/dgett.sock ]]; then
	echo "daemon not running" >&2
	exit 1
fi
feed "null $T probe\n" "$D"
if ! code 0; then
	printf '\n%sthe daemon does not support null deploys; restart it on this build%s\n%s\n' "$red" "$off" "$P" >&2
	exit 1
fi
i=$(index_of "$(commits probe)")
run "$D" rm "$i"
run "$D" ls
if ! last "cancelled pending dgett rm $i"; then
	printf '\n%sthe daemon is older than this build; restart it%s\n' "$red" "$off" >&2
	exit 1
fi
run "$D" rm "$T:probe"

section "null deploys"
feed "null $T main\nnull $T main\nnull $T main\nnull $T feat\n" "$D"
check "plumbing deploys 4" 'code 0 && [[ $(grep -c "^null $T:" <<<"$P") == 4 ]]'
check "ls shows 4" '[[ $(count) == 4 ]]'
run "$D" ls
nullrows=$(printf '%s' "$P" | fields | awk -F'\t' -v n="$T" '$2 == n { print $5, $7, $8, $9 }' | sort -u)
check "null rows: status null, no pid, env and hosts" '[[ $nullrows == "null - - -" ]]'
check "ls title is the hostname" '[[ $(head -n1 <<<"$P") == ┌─*" $(hostname) "*─┐ ]]'
check "ls headers" '[[ $(sed -n 2p <<<"$P" | fields) == "id	name	branch	commit	status	uptime	pid	env	host" ]]'
check "ls box corners" '[[ $(sed -n 3p <<<"$P") == ├*┤ && $(grep -m1 "^└" <<<"$P") == └*┘ ]]'
check "ls lines all the same width" '[[ $(grep "^[┌│├└]" <<<"$P" | while IFS= read -r l; do echo ${#l}; done | sort -u | wc -l) == 1 ]]'
check "null rows styled ls.null" 'raw "$(tv ls.null)null"'
feed "null $T main\nbogus\n" "$D"
check "a bad line deploys nothing" 'code 2 && [[ $(count) == 4 ]]'
feed "null a:b main\n" "$D"
check "invalid null name" 'code 1 && is plumbing.bad_null app=a:b branch=main'
feed "null $T 'x*'\n" "$D"
check "invalid null branch" 'code 1 && is plumbing.bad_null app=$T branch="'"'"'x*'"'"'"'

section "rm by name"
mapfile -t main < <(commits main)
feat=$(commits feat)
run "$D" rm "$T:main"
check "ambiguous branch asks for a commit" 'code 1 && is rm.pick_commit arg=$T:main n=3 targets=$T:main:${main[0]} targets=$T:main:${main[1]} targets=$T:main:${main[2]} all="'"'"'$T:main:*'"'"'"'
check "ambiguous branch removes nothing" '[[ $(count) == 4 ]]'
run "$D" rm "$T"
check "localname alone asks for a branch" 'code 1 && is rm.pick_branch name=$T targets=$T:main targets=$T:feat'
run "$D" rm "$T:nope"
check "unknown branch" 'code 1 && is rm.no_match arg=$T:nope targets=$T:main targets=$T:feat'
run "$D" rm "$T:main:zzzz"
check "unknown commit on a branch" 'code 1 && is rm.no_match arg=$T:main:zzzz targets=$T:main:${main[0]} targets=$T:main:${main[1]} targets=$T:main:${main[2]}'
run "$D" rm zzzzzzz
check "unknown commit" 'code 1 && is rm.no_match.none arg=zzzzzzz'
run "$D" rm "$T:feat"
check "single deploy on a branch" 'code 0 && is rm.removed target=$T:feat:$feat && [[ $(count) == 3 ]]'
run "$D" rm "$T:main:${main[0]:0:5}"
check "branch and commit prefix" 'code 0 && is rm.removed target=$T:main:${main[0]} && [[ $(count) == 2 ]]'
run "$D" rm "${main[1]}"
check "bare commit" 'code 0 && is rm.removed target=$T:main:${main[1]} && [[ $(count) == 1 ]]'
feed "null $T main\nnull $T main\nnull $T main\n" "$D"
run "$D" rm "$T:main:*"
check "branch wildcard" 'code 0 && [[ $(grep -c "^removed $T:main:" <<<"$P") == 4 && $(count) == 0 ]]'

section "rm several"
feed "null $T main\nnull $T main\nnull $T main\nnull $T feat\n" "$D"
mapfile -t main < <(commits main)
feat=$(commits feat)
run "$D" rm "$T:main:${main[0]}" "$T:feat"
check "several explicit, no confirmation" 'code 0 && says rm.removed target=$T:main:${main[0]} && says rm.removed target=$T:feat:$feat && [[ $(count) == 2 ]]'
run "$D" rm "$T:main:${main[1]}" "$T:main:zzzz"
check "one bad argument removes nothing" 'code 1 && is rm.no_match arg=$T:main:zzzz targets=$T:main:${main[1]} targets=$T:main:${main[2]} && [[ $(count) == 2 ]]'
run "$D" rm "$T:main:${main[1]}" "$T:main"
check "one ambiguous argument removes nothing" 'code 1 && is rm.pick_commit arg=$T:main n=2 targets=$T:main:${main[1]} targets=$T:main:${main[2]} all="'"'"'$T:main:*'"'"'" && [[ $(count) == 2 ]]'
run "$D" rm "$T:main:${main[1]}" "$T:main:${main[1]}"
check "duplicates removed once" 'code 0 && [[ $(grep -c "^removed" <<<"$P") == 1 && $(count) == 1 ]]'
run "$D" rm "$T:main:${main[2]}" "${main[2]}"
check "same deploy named two ways removed once" 'code 0 && [[ $(grep -c "^removed" <<<"$P") == 1 && $(count) == 0 ]]'

section "rm N"
feed "null $T main\nnull $T main\nnull $T main\n" "$D"
mapfile -t main < <(commits main)
a=$(index_of "${main[0]}")
b=$(index_of "${main[1]}")
c=$(index_of "${main[2]}")
run "$D" rm "$a"
check "rm N asks" 'code 1 && raw "$(tm rm.confirm_index target=$T:main:${main[0]} n=$a)" && [[ $(rows | grep -c .) == 3 ]]'
mapfile -t main < <(commits main)
a=$(index_of "${main[0]}")
b=$(index_of "${main[1]}")
c=$(index_of "${main[2]}")
run "$D" rm "$a"
run "$D" rm "$a"
check "rm N twice removes" 'code 0 && is rm.removed target=$T:main:${main[0]}'
run "$D" rm "$a"
check "removed since the last ls" 'code 1 && raw "$(tm rm.index_gone n=$a)"'
run "$D" rm "$b"
run "$D" rm 999
check "rm N out of range" 'code 1 && raw "$(tm rm.no_index n=999)"'
check "out of range cancels the pending rm" 'ends rm.cancelled cmd="dgett rm $b"'
run "$D" rm "$b"
check "after a cancel rm N asks again" 'code 1 && is rm.confirm_index target=$T:main:${main[1]} n=$b'
run "$D" rm "$c"
check "another index cancels" 'code 1 && says rm.confirm_index target=$T:main:${main[2]} n=$c && ends rm.cancelled cmd="dgett rm $b"'
tv yellow >/dev/null
tm rm.no_index n=1 >/dev/null
run "$D" -h
check "ux plumbing doesn't cancel, -h does" 'ends rm.cancelled cmd="dgett rm $c"'
run "$D" rm "$c"
run "$D" 1 2
check "a typo cancels" 'ends rm.cancelled cmd="dgett rm $c"'
run "$D" rm "$c"
feed "help\n" "$D"
check "plumbing cancels" 'ends rm.cancelled cmd="dgett rm $c"'
run "$D" rm "$c"
run "$D" rm zzzzzzz
check "a failed rm cancels" 'ends rm.cancelled cmd="dgett rm $c"'
run "$D" -h
check "nothing pending, no notice" 'is usage caddy_dir=/etc/caddy/dgett caddyfile=/etc/caddy/Caddyfile global=$cfg'
run "$D" rm "$c"
(cd "$work" && "$D" ls >/dev/null 2>&1)
mapfile -t main < <(commits main)
b=$(index_of "${main[0]}")
c=$(index_of "${main[1]}")
run "$D" rm "$b"
run "$D" rm "$b"
check "ls in between cancels, then twice confirms" 'code 0 && is rm.removed target=$T:main:${main[0]}'
run "$D" rm "$T:main:*"
check "rm N section leaves nothing" '[[ $(count) == 0 ]]'

section "rm N N"
feed "null $T main\nnull $T main\nnull $T feat\n" "$D"
mapfile -t main < <(commits main)
feat=$(commits feat)
x=$(index_of "${main[0]}")
y=$(index_of "${main[1]}")
z=$(index_of "$feat")
before=$(count)
run "$D" rm "$x" "$y"
check "several indexes ask with their names" 'code 1 && is rm.confirm_index target="$T:main:${main[0]}, $T:main:${main[1]}" n="$x $y"'
check "several indexes remove nothing" '[[ $(count) == $before ]]'
x=$(index_of "${main[0]}")
y=$(index_of "${main[1]}")
z=$(index_of "$feat")
run "$D" rm "$x" "$y"
run "$D" rm "$y" "$x"
check "another order cancels" 'code 1 && says rm.confirm_index target="$T:main:${main[1]}, $T:main:${main[0]}" n="$y $x" && ends rm.cancelled cmd="dgett rm $x $y"'
run "$D" rm "$x" "$x"
check "the same index twice asks once" 'code 1 && says rm.confirm_index target=$T:main:${main[0]} n="$x $x"'
run "$D" rm "$x" 999
check "several indexes, one out of range" 'code 1 && raw "$(tm rm.no_index n=999)" && ends rm.cancelled cmd="dgett rm $x $x"'
run "$D" rm "$x" "$T:feat"
check "index mixed with a name" 'code 1 && is rm.confirm names="$T:main:${main[0]}, $T:feat" args="$T:main:${main[0]} $T:feat"'
run "$D" rm "$x" zzzzzzz
check "index mixed with a bad name" 'code 1 && is rm.no_match.none arg=zzzzzzz'
run "$D" rm "$x" "$z"
run "$D" rm "$x" "$z"
check "rm N N twice removes" 'code 0 && says rm.removed target=$T:main:${main[0]} && says rm.removed target=$T:feat:$feat && [[ $(count) == $((before - 2)) ]]'
run "$D" rm "$T:main"
check "rm N N section leaves nothing" '[[ $(count) == 0 ]]'

section "background commands"
# bg CMD... runs "dgett $T CMD... &" from an interactive shell on a pty, so
# job control puts dgett in a background process group. $T execs CMD, so
# the row's name is $T.
mkdir -p "$work/bin"
printf '#!/bin/sh\nexec "$@"\n' >"$work/bin/$T"
chmod +x "$work/bin/$T"
# bg_ntfy is bg with "echo ntfy |" in front.
bg() {
	local q
	printf -v q '%q ' "$D" "$work/bin/$T" "$@"
	OUT=$(cd "$work" && script -qec "bash --norc -ic 'cd $work; ${pipe-}$q & wait'" /dev/null 2>&1 </dev/null)
	CODE=$?
	P=$(printf '%s' "$OUT" | strip)
}
bg_ntfy() { pipe="echo ntfy | " bg "$@"; }
# procs prints "index status pid" for the suite's background commands.
procs() { (cd "$work" && "$D" ls 2>/dev/null) | strip | fields | awk -F'\t' -v n="$T" '$2 == n && $4 == "proc" { print $1 "\t" $5 "\t" $7 }'; }
# until_status STATUS waits up to 5s for a row with STATUS.
until_status() { for _ in $(seq 50); do procs | grep -q "	$1	" && return 0; sleep 0.1; done; return 1; }
bg sh -c 'echo hi; exit 3'
check "& prints nothing" 'lacks "started" && lacks "$T"'
check "failed exit shows in ls" 'until_status "failed 3"'
run "$D" log "$(procs | awk -F'\t' '$2 == "failed 3" { print $1 }')"
check "log prints a finished command's output" 'code 0 && has "hi"'
bg sh -c 'sleep 1; echo late'
until_status running
run "$D" log "$(procs | awk -F'\t' '$2 == "running" { print $1 }')"
check "log follows a running command until it ends" 'code 0 && has "late"'
run "$D" log 999
check "log of a missing index" 'code 1 && says rm.no_index n=999'
bg true
check "exit 0 shows as exited" 'until_status exited'
bg sleep 30
# A listener stands in for ntfy, appending each POST body to $posts.
posts=$work/posts
python3 -c '
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(s):
        body = s.rfile.read(int(s.headers["Content-Length"]))
        open(sys.argv[1], "ab").write(body + b"\n")
        s.send_response(200); s.end_headers()
    def log_message(*a): pass
srv = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1] + ".port", "w").write(str(srv.server_port))
srv.serve_forever()' "$posts" &
listener=$!
for _ in $(seq 50); do [[ -s $posts.port ]] && break; sleep 0.1; done
bg_ntfy true
check "ntfy without a notify URL" 'has "ntfy needs a notify URL in $cfg"'
cp "$cfg" "$cfg.bak" 2>/dev/null
echo "notify = \"http://127.0.0.1:$(<"$posts.port")\"" >>"$cfg"
bg sh -c 'exit 5'
until_status "failed 5"
sleep 0.5
check "no notify without ntfy" '[[ ! -s $posts ]]'
bg_ntfy sh -c 'exit 4'
for _ in $(seq 50); do [[ -s $posts ]] && break; sleep 0.1; done
check "echo ntfy POSTs how a command ended" '[[ $(<"$posts") == "$T exited 4 on $(hostname)" ]]'
kill "$listener"
if [[ -f $cfg.bak ]]; then mv "$cfg.bak" "$cfg"; else rm "$cfg"; fi
check "a long command is running" 'until_status running'
bg sh -c 'echo oops >&2; sleep 30'
erroring=$(tv ls.erroring)
for _ in $(seq 50); do (cd "$work" && "$D" ls 2>/dev/null) | grep -qF "${erroring}running" && break; sleep 0.1; done
run "$D" ls
check "a running command that wrote to stderr is ls.erroring" 'raw "${erroring}running"'
pid=$(procs | awk -F'\t' '$2 == "running" { print $3 }' | head -n1)
run "$D" rm "$T:$(basename "$work"):*"
check "rm removes them all" 'code 0 && [[ $(grep -c "^removed" <<<"$P") == 7 ]] && [[ -z $(procs) ]]'
check "rm kills a running command" '[[ -n $pid ]] && ! kill -0 "$pid" 2>/dev/null'
OUT=$(cd "$work" && script -qec "bash --norc -ic 'cd $work; $D nonexistent-zzz & wait \$!; echo code=\$?'" /dev/null 2>&1 </dev/null)
P=$(printf '%s' "$OUT" | strip)
check "a missing program is refused before the daemon" 'says run.not_found cmd=nonexistent-zzz && has "code=127" && lacks "started"'

if [[ $tier == large ]]; then
	section "large"
	n=250
	lines=$(for ((k = 0; k < n; k++)); do echo "null $T big"; done)
	start=$(date +%s%N)
	feed "$lines\n" "$D"
	ms=$((($(date +%s%N) - start) / 1000000))
	check "$n null deploys in one pipe (${ms}ms)" 'code 0 && [[ $(count big) == $n ]]'
	run "$D" ls
	check "commits are unique" '[[ $(rows | awk "{print \$3}" | sort | uniq -d | wc -l) == 0 ]]'
	big=$(rows | awk '$1 >= 100 && $2 == "big" { print $1, $3; exit }')
	bi=${big% *}
	bc=${big#* }
	run "$D" rm "$bi"
	run "$D" rm "$bi"
	check "3-digit index removes" 'code 0 && is rm.removed target=$T:big:$bc'
	run "$D" 1000
	check "4-digit number is not an index" '! says unknown_command.rm args=1000'

	for ((k = 0; k < 10; k++)); do
		(cd "$work" && for ((j = 0; j < 10; j++)); do echo "null $T par"; done | "$D" >/dev/null 2>&1) &
	done
	wait
	check "10 parallel pipes of 10" '[[ $(count par) == 100 ]]'
	for ((k = 0; k < 10; k++)); do (cd "$work" && "$D" ls >/dev/null 2>&1) & done
	wait
	check "parallel ls" '[[ $(count par) == 100 ]]'

	start=$(date +%s%N)
	run "$D" rm "$T:big:*" "$T:par:*"
	ms=$((($(date +%s%N) - start) / 1000000))
	check "remove $((n - 1 + 100)) at once (${ms}ms)" 'code 0 && [[ $(grep -c "^removed" <<<"$P") == $((n - 1 + 100)) && $(count big) == 0 && $(count par) == 0 ]]'
fi

printf '\n\n%d passed, %d failed\n' "$pass" "$fail"
for f in "${failed[@]}"; do printf '  %s%s%s\n' "$red" "$f" "$off"; done
((fail == 0))
