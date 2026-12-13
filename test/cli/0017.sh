#!/bin/bash
set -ex

name=$(basename $0)
root="$(dirname $(dirname $(dirname $0)))"
gomtree=$(go run ${root}/test/realpath/main.go ${root}/gomtree)
t=$(mktemp -d /tmp/go-mtree.XXXXXX)

echo "[${name}] Running in ${t}"

# -bsd-keywords only filters keywords, so it must not bring back a removed "type"
${gomtree} validate -c -R all -bsd-keywords -p ${root}/testdata > ${t}/all.out
(! grep -q 'type=' ${t}/all.out)

${gomtree} validate -c -R type -bsd-keywords -p ${root}/testdata > ${t}/type.out
(! grep -q 'type=' ${t}/type.out)
grep -q 'size=' ${t}/type.out

rm -rf ${t}
