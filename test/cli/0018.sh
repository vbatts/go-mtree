#!/bin/bash
set -e

name=$(basename $0)
root="$(dirname $(dirname $(dirname $0)))"
gomtree=$(go run ${root}/test/realpath/main.go ${root}/gomtree)
t=$(mktemp -d -t go-mtree.XXXXXX)

echo "[${name}] Running in ${t}"
# This test is for `gomtree oci` handing over to a gomtree-oci executable. It
# uses a stand-in, as the real one is in a separate module.

mkdir -p ${t}/bin ${t}/path
cp ${gomtree} ${t}/bin/gomtree
gomtree=${t}/bin/gomtree

# not installed: fails, and says what is missing
if PATH=${t}/path ${gomtree} oci show 2> ${t}/stderr ; then
	echo "[${name}] expected a failure without gomtree-oci"
	exit 1
fi
grep -q 'go install .*gomtree-oci' ${t}/stderr

standin() {
	cat > "$1" <<EOF
#!/bin/sh
echo "from $2 debug=\$DEBUG"
for a in "\$@" ; do echo "<\$a>" ; done
cat
exit 42
EOF
	chmod +x "$1"
}

check() {
	local rc=0
	echo "stdin" | DEBUG= PATH="${t}/path:${PATH}" ${gomtree} "$@" > ${t}/out || rc=$?
	if [ ${rc} -ne 42 ] ; then
		echo "[${name}] expected exit code 42, got ${rc}"
		exit 1
	fi
	diff -u ${t}/expected ${t}/out
}

# found in $PATH, with arguments, stdin and exit code passed through
standin ${t}/path/gomtree-oci path
printf '%s\n' "from path debug=" "<show>" "<--unknown>" "<-k>" "<a b>" "<-->" "<--help>" "stdin" > ${t}/expected
check oci show --unknown -k "a b" -- --help

printf '%s\n' "from path debug=" "<--help>" "stdin" > ${t}/expected
check oci --help

# the one next to gomtree is preferred, and --debug is passed on
standin ${t}/bin/gomtree-oci sibling
printf '%s\n' "from sibling debug=1" "<help>" "stdin" > ${t}/expected
check --debug oci help

rm -rf ${t}
