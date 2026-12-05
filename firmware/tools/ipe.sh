#!/bin/sh
# Program a PIC18F4520 with a PICkit 3 through MPLAB IPE.
# Usage: ipe.sh connect | disconnect | erase | flash <hex>
# connect keeps a Boost session open so later flashes skip the tool startup.
# POWER=-W5.0 powers the board from the PICkit. Leave it empty when J1 powers it.
set -e
IPE=${IPE:-/Applications/microchip/mplabx/v6.20/mplab_platform/mplab_ipe}
BOOST_PORT=${BOOST_PORT:-2012}
DEV="-P18F4520 -TPPK3 $POWER"

boost() (
	. "$IPE/jdkloc"
	cd "$IPE"
	export PATH="$IPE/../bin:$PATH"    # Boost starts ipecmd from PATH
	# The Boost server listens on TCP. Only accept local connections.
	exec /usr/bin/sandbox-exec -p '(version 1) (allow default) (deny network-inbound (remote ip "*:*")) (allow network-inbound (remote ip "localhost:*"))' \
		"$jdkhome/bin/java" -jar ipecmdboost.jar "-OY$BOOST_PORT" "$@"
)
connected() { lsof -nPt -iTCP:"$BOOST_PORT" -sTCP:LISTEN > /dev/null 2>&1; }
run() {
	if connected; then boost $DEV "$@"; else "$IPE/bin/ipecmd.sh" $DEV "$@"; fi
}

case $1 in
connect)    if connected; then echo "Already connected on port $BOOST_PORT"; else boost $DEV -OK -OL; fi ;;
disconnect) if connected; then boost -OQ; else echo "Not connected"; fi ;;
erase)      run -E ;;
flash)      run "-F$2" -M -Y -OL ;;
*)          echo "usage: $0 connect|disconnect|erase|flash <hex>" >&2; exit 2 ;;
esac
