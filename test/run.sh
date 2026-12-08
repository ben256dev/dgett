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

strip() { sed -E 's/\x1b\[[0-9;]*m//g'; }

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
	targets=$(rows | awk -v n="$T" '{ print n ":" $2 ":" $3 }')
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
check "plumbing help" 'code 0 && has "usage: echo [COMMAND]... | dgett" && has "null <localname> <branch>"'
feed 'bogus x\n' "$D"
check "unknown plumbing command" 'code 2 && has "unknown plumbing command: bogus x" && has "echo help | dgett"'
feed 'null onlyname\n' "$D"
check "null with one argument" 'code 2 && has "unknown plumbing command: null onlyname"'
feed 'null a b c\n' "$D"
check "null with three arguments" 'code 2 && has "unknown plumbing command"'
feed '\n\n  \n' "$D"
check "blank stdin is not plumbing" 'lacks "plumbing"'
feed '' "$D"
check "empty stdin is not plumbing" 'lacks "plumbing"'
run "$D" -h
check "help mentions plumbing" 'code 0 && has "echo help | dgett" && has "ls index"'
run "$D" rm
check "rm with no arguments" 'code 2 && has "missing deployment identifier" && has "dgett rm <N|commit|localname:branch[:commit]>..."'
run "$D" 1
check "dgett N suggests rm" 'code 2 && has "unknown command: 1" && has "did you mean to remove by ls index?" && has "dgett rm 1"'
run "$D" 1 2 30
check "dgett N N N suggests rm" 'code 2 && has "dgett rm 1 2 30"'
run "$D" 1 abc
check "dgett N word is not an index" 'lacks "remove by ls index"'
run "$D" 1000
check "4 digits is not an index" 'lacks "remove by ls index"'

section "remotes"
# after the go build and go test, which read their own settings from here
export XDG_CONFIG_HOME=$work/config
cfg=$XDG_CONFIG_HOME/dgett/config.toml
repo_t=$work/repo
mkdir -p "$(dirname "$cfg")" "$repo_t"
git -C "$repo_t" init -q
run "$D"
check "deploy outside a repo" 'code 1 && has "dgett deploys the git repo in the current folder, and there isn'"'"'t one here" && has "dgett ls" && has "dgett -h"'
check "no raw git error" 'lacks "fatal:" && lacks "exit status"'
runin "$repo_t" "$D"
check "deploy without .dgett" 'code 1 && has "missing .dgett" && has "example .dgett:"'
run "$D" foo
check "unknown command, no remotes anywhere" 'code 2 && has "unknown command: foo" && has "no remotes in $cfg" && has "remotes = { foo = \"user@host\" }"'
for sub in ls "rm 1" x.env -h full.dgett; do
	run "$D" 256 $sub
	check "dgett <new remote> $sub suggests a global remote" 'code 2 && has "unknown remote: 256" && has "remotes = { 256 = \"user@host\" }" && has "add to $cfg" && lacks "unknown command" && lacks "did you mean to deploy"'
done
run "$D" 256 bogus
check "dgett <word> <non-command> is still an unknown command" 'code 2 && has "unknown command: 256" && lacks "unknown remote"'
printf 'remotes = { 256 = "ben@ssh.example", pi = "ben@pi.local" }\n' >"$cfg"
run "$D" foo
check "global remotes listed outside a repo" 'code 2 && has "remotes:" && has "256  ben@ssh.example" && has "pi   ben@pi.local" && has "$cfg"'
check "add hint for the global file" 'has "remotes = { 256 = \"ben@ssh.example\", pi = \"ben@pi.local\", foo = \"user@host\" }"'
run "$D" p
check "close match outside a repo" 'code 2 && has "did you mean to deploy to remote pi?" && has "dgett pi"'
run "$D" 25 ls
check "close remote with a command" 'code 2 && has "unknown remote: 25" && has "did you mean remote 256?" && has "dgett 256 ls" && has "run ls on 256"'
check "close remote lists remotes and the global add hint" 'has "remotes:" && has "remotes = { 256 = \"ben@ssh.example\", pi = \"ben@pi.local\", 25 = \"user@host\" }"'
printf 'run = "true"\nremotes = { x = "a@b" }\n' >"$repo_t/.dgett"
runin "$repo_t" "$D" zz
check "global and .dgett remotes merged" 'code 2 && has "256  ben@ssh.example" && has "x    a@b" && has "$repo_t/.dgett"'
check "add hints for both files" 'has "# add to .dgett" && has "add to $cfg"'
runin "$repo_t" "$D" zz ls
check "in a repo a remote command suggests only the global file" 'code 2 && has "unknown remote: zz" && lacks "add to .dgett" && has "add to $cfg"'
printf 'run = "true"\nremotes = { 256 = "ben@ssh.example" }\n' >"$repo_t/.dgett"
runin "$repo_t" "$D" zz
check "a matching duplicate is fine" 'code 2 && [[ $(grep -c "256  ben@ssh.example" <<<"$P") == 1 ]] && lacks "conflict"'
printf 'run = "true"\nremotes = { 256 = "ben@old.example" }\n' >"$repo_t/.dgett"
runin "$repo_t" "$D" 256 ls
check "conflict refuses" 'code 1 && has "remote 256 is ben@ssh.example in $cfg" && has "but ben@old.example in $repo_t/.dgett"'
check "conflict says they must match" 'has "they must match:" && has "remotes = { 256 = \"ben@old.example\" }   # in $cfg" && has "remotes = { 256 = \"ben@ssh.example\" }   # in $repo_t/.dgett"'
runin "$repo_t" "$D" 256
check "conflict refuses a deploy too" 'code 1 && has "they must match:"'
runin "$repo_t" "$D" 256 NOT_AN_APP.env --copy
check "conflict refuses an env copy" 'code 1 && has "they must match:"'
runin "$repo_t" "$D" zz
check "conflict listed with both files" 'code 2 && [[ $(grep -c "conflict" <<<"$P") == 2 ]]'
runin "$repo_t" "$D" pi NOT_AN_APP.env --copy
check "other remotes still work with a conflict present" 'lacks "they must match"'
rm "$repo_t/.dgett"
printf 'bogus = 1\n' >"$cfg"
run "$D" zz
check "unknown key in the global config" 'code 1 && has "$cfg: unknown key \"bogus\""'
printf 'remotes = [\n' >"$cfg"
run "$D" zz
check "broken global config" 'code 1 && has "$cfg:" && has "line 1"'
run "$D" -h
check "a broken global config only fails remote lookups" 'code 0'
printf 'remotes = { ls = "a@b" }\n' >"$cfg"
run "$D" zz
check "reserved remote name in the global config" 'code 1 && has "bad remote name \"ls\""'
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
	check "placeholder target refused ($sub)" 'code 1 && has "remote 256 in $cfg is still the placeholder user@host:" && has "      1 | remotes = { 256 = \"user@host\" }" && has "^^^^^^^^^^^" && lacks "ssh:"'
done
run "$D" 256
check "placeholder target refused (deploy)" 'code 1 && has "still the placeholder"'
printf '# remotes\nremotes = { pi = "ben@pi.local", 256 = "ben@nowhere.invalid" }\n' >"$cfg"
run timeout 20 "$D" 256 ls
check "unreachable remote points at the config" 'code 255 && has "ssh:" && has "could not reach remote 256, check its target in $cfg:" && has "      2 | remotes = { pi = \"ben@pi.local\", 256 = \"ben@nowhere.invalid\" }" && has "^^^^^^^^^^^^^^^^^^^^^"'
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
check "ls headers" '[[ $(sed -n 2p <<<"$P" | fields) == "#	name	branch	commit	status	uptime	pid	env	hosts" ]]'
check "ls box corners" '[[ $(sed -n 3p <<<"$P") == ├*┤ && $(grep -m1 "^└" <<<"$P") == └*┘ ]]'
check "ls lines all the same width" '[[ $(grep "^[┌│├└]" <<<"$P" | while IFS= read -r l; do echo ${#l}; done | sort -u | wc -l) == 1 ]]'
check "null rows styled dark gray" 'raw $'"'"'\033[38;5;238mnull\033[0m'"'"''
feed "null $T main\nbogus\n" "$D"
check "a bad line deploys nothing" 'code 2 && [[ $(count) == 4 ]]'
feed "null a:b main\n" "$D"
check "invalid null name" 'code 1 && has "invalid null deploy"'
feed "null $T 'x*'\n" "$D"
check "invalid null branch" 'code 1 && has "invalid null deploy"'

section "rm by name"
mapfile -t main < <(commits main)
feat=$(commits feat)
run "$D" rm "$T:main"
check "ambiguous branch header" 'code 1 && has "specify a commit for $T:main, it matches 3 deployments"'
check "ambiguous branch lists commits" 'has "dgett rm $T:main:${main[0]}" && has "dgett rm $T:main:${main[2]}"'
check "ambiguous branch offers *" 'has "dgett rm '"'"'$T:main:*'"'"'"'
check "ambiguous branch has no comments" 'lacks "#"'
check "ambiguous branch is gold" 'raw $'"'"'\033[38;5;136mdgett rm '"'"''
check "ambiguous branch removes nothing" '[[ $(count) == 4 ]]'
run "$D" rm "$T"
check "localname alone asks for a branch" 'code 1 && has "specify a branch for $T" && has "dgett rm $T:main" && has "dgett rm $T:feat"'
run "$D" rm "$T:nope"
check "unknown branch" 'code 1 && has "no deployment matches $T:nope" && has "dgett rm $T:main"'
run "$D" rm "$T:main:zzzz"
check "unknown commit on a branch" 'code 1 && has "no deployment matches $T:main:zzzz" && has "dgett rm $T:main:${main[1]}"'
run "$D" rm zzzzzzz
check "unknown commit" 'code 1 && has "no deployment matches zzzzzzz" && has "dgett ls"'
run "$D" rm "$T:feat"
check "single deploy on a branch" 'code 0 && has "removed $T:feat:$feat" && [[ $(count) == 3 ]]'
run "$D" rm "$T:main:${main[0]:0:5}"
check "branch and commit prefix" 'code 0 && has "removed $T:main:${main[0]}" && [[ $(count) == 2 ]]'
run "$D" rm "${main[1]}"
check "bare commit" 'code 0 && has "removed $T:main:${main[1]}" && [[ $(count) == 1 ]]'
feed "null $T main\nnull $T main\nnull $T main\n" "$D"
run "$D" rm "$T:main:*"
check "branch wildcard" 'code 0 && [[ $(grep -c "^removed $T:main:" <<<"$P") == 4 && $(count) == 0 ]]'

section "rm several"
feed "null $T main\nnull $T main\nnull $T main\nnull $T feat\n" "$D"
mapfile -t main < <(commits main)
feat=$(commits feat)
run "$D" rm "$T:main:${main[0]}" "$T:feat"
check "several explicit, no confirmation" 'code 0 && has "removed $T:main:${main[0]}" && has "removed $T:feat:$feat" && [[ $(count) == 2 ]]'
run "$D" rm "$T:main:${main[1]}" "$T:main:zzzz"
check "one bad argument removes nothing" 'code 1 && has "no deployment matches $T:main:zzzz" && [[ $(count) == 2 ]]'
run "$D" rm "$T:main:${main[1]}" "$T:main"
check "one ambiguous argument removes nothing" 'code 1 && has "specify a commit for $T:main" && [[ $(count) == 2 ]]'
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
check "rm N asks" 'code 1 && has "are you sure you want to delete $T:main:${main[0]}?" && [[ $(rows | grep -c .) == 3 ]]'
check "rm N confirm hint" 'has "run again to confirm:"$'"'"'\n'"'"'"dgett rm $a" && lacks "#"'
check "rm N confirm hint is gold" 'raw $'"'"'\033[38;5;136mrun again to confirm:'"'"''
mapfile -t main < <(commits main)
a=$(index_of "${main[0]}")
b=$(index_of "${main[1]}")
c=$(index_of "${main[2]}")
run "$D" rm "$a"
run "$D" rm "$a"
check "rm N twice removes" 'code 0 && has "removed $T:main:${main[0]}"'
run "$D" rm "$a"
check "removed since the last ls" 'code 1 && has "deployment #$a was removed since the last dgett ls" && has "dgett ls"'
run "$D" rm "$b"
run "$D" rm 999
check "rm N out of range" 'code 1 && has "no deployment #999"'
check "out of range cancels the pending rm" 'last "cancelled pending dgett rm $b"'
run "$D" rm "$b"
check "after a cancel rm N asks again" 'code 1 && has "are you sure"'
run "$D" rm "$c"
check "another index cancels" 'code 1 && has "are you sure" && last "cancelled pending dgett rm $b"'
check "cancel notice is bright yellow" 'raw $'"'"'\033[93mcancelled pending dgett rm '"'"''
run "$D" -h
check "-h cancels" 'last "cancelled pending dgett rm $c"'
run "$D" rm "$c"
run "$D" 1 2
check "a typo cancels" 'last "cancelled pending dgett rm $c"'
run "$D" rm "$c"
feed "help\n" "$D"
check "plumbing cancels" 'last "cancelled pending dgett rm $c"'
run "$D" rm "$c"
run "$D" rm zzzzzzz
check "a failed rm cancels" 'last "cancelled pending dgett rm $c"'
run "$D" -h
check "nothing pending, no notice" 'lacks "cancelled pending"'
run "$D" rm "$c"
(cd "$work" && "$D" ls >/dev/null 2>&1)
mapfile -t main < <(commits main)
b=$(index_of "${main[0]}")
c=$(index_of "${main[1]}")
run "$D" rm "$b"
run "$D" rm "$b"
check "ls in between cancels, then twice confirms" 'code 0 && has "removed $T:main:${main[0]}"'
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
check "several indexes ask" 'code 1 && has "are you sure you want to delete $T:main:${main[0]}, $T:main:${main[1]}?"'
check "several indexes translate" 'has "run to confirm:"$'"'"'\n'"'"'"dgett rm $T:main:${main[0]} $T:main:${main[1]}"'
check "several indexes remove nothing" '[[ $(count) == $before ]]'
x=$(index_of "${main[0]}")
z=$(index_of "$feat")
run "$D" rm "$x" "$T:feat"
check "index mixed with a name" 'code 1 && has "dgett rm $T:main:${main[0]} $T:feat"'
run "$D" rm "$x" zzzzzzz
check "index mixed with a bad name" 'code 1 && has "no deployment matches zzzzzzz" && lacks "are you sure"'
run "$D" rm "$x" 999
check "several indexes, one out of range" 'code 1 && has "no deployment #999" && lacks "are you sure"'
run "$D" rm "$x" "$x"
check "the same index twice still asks" 'code 1 && has "are you sure"'
x=$(index_of "${main[0]}")
y=$(index_of "${main[1]}")
run "$D" rm "$x" "$y"
suggested=$(printf '%s' "$P" | tail -n1)
run bash -c "cd '$work' && ${suggested/dgett/$D}"
check "the suggested command removes them" 'code 0 && [[ $(grep -c "^removed" <<<"$P") == 2 ]]'
run "$D" rm "$T:feat"
check "rm N N section leaves nothing" '[[ $(count) == 0 ]]'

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
	check "3-digit index removes" 'code 0 && has "removed $T:big:$bc"'
	run "$D" 1000
	check "4-digit number is not an index" 'lacks "remove by ls index"'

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
