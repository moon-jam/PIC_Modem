/* Bench test: the modem firmware (src/main.c) with no PC needed on the PIC side.
 * At power-up it goes off-hook and sends the 980 Hz V.21 originate mark nonstop,
 * without waiting for the answer tone, and sends TEST_MSG every second from the
 * start, whether or not it hears the remote. After 200 ms of 1650 Hz answer mark
 * it goes online (LED_CD on). Losing the remote
 * carrier only drops it back to waiting: it stays off-hook and keeps sending 980 Hz.
 * Only ATH hangs up (it redials 3 s later). The UART still works as usual.
 *
 * Build (from build/autodial), with modem.c's RX `level` made visible:
 *   sed 's/^static uint8_t tx_cnt, rx_cnt, rx_sr, level = 1,/volatile uint8_t level = 1;\nstatic uint8_t tx_cnt, rx_cnt, rx_sr,/' \
 *       ../../src/modem.c > modem_t.c
 *   xc8-cc -mcpu=18F4520 -mdfp=<DFP> -Os -I../../src ../../test/autodial.c modem_t.c -o autodial.elf
 */
#include <xc.h>
#include <stdint.h>
#include "../src/modem.h"

#pragma config OSC = HSPLL, FCMEN = OFF, IESO = OFF, PWRT = ON, WDT = OFF
#pragma config PBADEN = OFF, CCP2MX = PORTC, MCLRE = ON, LVP = OFF, XINST = OFF

#define SEC        BAUD             /* ticks per second */
#define GUARD      SEC              /* silence around +++ */

#define REDIAL   (3 * SEC)
#define TEST_MSG "HELLO FROM PIC\r\n"

#define MARK_HOLD (SEC / 5)         /* 200 ms of answer mark before we reply */

static uint16_t sent;               /* when TEST_MSG last went out */
static uint16_t mark_since;         /* last time the line was not answer mark */
extern volatile uint8_t level;      /* modem.c RX bit, 1 = 1650 Hz mark; the build
                                     * exports it from a copy of modem.c */

#define HOOK    LATCbits.LATC0
#define LED_OH  LATDbits.LATD0

static enum { COMMAND, DIALING, ONLINE } mode;
static uint16_t now, since;         /* in ticks; since = start of the current wait */
static uint8_t echo = 1, plus, len;
static char line[32];

static void put(char c)
{
    while (!TXIF)
        ;
    TXREG = c;
}

static void say(const char *s)
{
    put('\r');
    put('\n');
    while (*s)
        put(*s++);
    put('\r');
    put('\n');
}

static void hangup(void)
{
    tx_on = 0;
    HOOK = LED_OH = 0;
    mode = COMMAND;
    since = now;                    /* redial timer starts here */
}

static void online(void)
{
    line_flush();
    say("CONNECT 300");
    mode = ONLINE;
}

static void command(void)
{
    const char *p = line;

    line[len] = 0;
    len = 0;
    if (!*p)
        return;
    if ((p[0] | 0x20) != 'a' || (p[1] | 0x20) != 't')
        goto error;
    for (p += 2; *p; p++) {
        switch (*p | 0x20) {
        case ' ':
            break;
        case 'e':
            echo = p[1] == '1';
            if (p[1] == '0' || p[1] == '1')
                p++;
            break;
        case 'h':
            hangup();
            if (p[1] == '0')
                p++;
            break;
        case 'z':
            hangup();
            echo = 1;
            break;
        case 'd':       /* the number is ignored: the line goes straight to the remote modem */
            HOOK = LED_OH = 1;
            tx_on = 1;                     /* 980 Hz mark from the start */
            mark_since = now;
            mode = DIALING;
            since = now;
            return;
        case 'o':
            if (!tx_on || !carrier)
                goto error;
            online();
            return;
        default:
            goto error;
        }
    }
    say("OK");
    return;
error:
    say("ERROR");
}

void main(void)
{
    uint8_t last = 0;
    int16_t c;

    ADCON1 = 0x0E;      /* AN0 (RX_FILT) analog, the rest digital */
    LATA = LATB = LATC = LATD = LATE = 0;
    TRISA = 0x01;
    TRISB = 0xC0;       /* PGC, PGD */
    TRISC = 0xFA;       /* RC0 HOOK and RC2 TX_PWM out */
    TRISD = 0x00;       /* RD0 LED_OH, RD1 LED_CD */
    TRISE = 0x00;

    SPBRGH = 1041 >> 8; /* 40 MHz / (4 x 1042) = 9597 baud */
    SPBRG = 1041 & 0xFF;
    BAUDCON = 0x08;     /* BRG16 */
    TXSTA = 0x24;       /* TXEN, BRGH */
    RCSTA = 0x90;       /* SPEN, CREN */
    modem_init();

    HOOK = LED_OH = 1;              /* auto ATD */
    tx_on = 1;                     /* 980 Hz mark from the start */
    mark_since = now;
    mode = DIALING;
    since = now;

    for (;;) {
        uint8_t t = ticks;
        now += (uint8_t)(t - last);
        last = t;

        if (OERR)
            CREN = 0, CREN = 1;
        c = RCIF ? RCREG : -1;

        switch (mode) {
        case COMMAND:
            if (c < 0) {
                if (!HOOK && now - since >= REDIAL) {   /* auto redial */
                    HOOK = LED_OH = 1;
                    tx_on = 1;                     /* 980 Hz mark from the start */
                    mark_since = now;
                    mode = DIALING;
                    since = now;
                }
                break;
            }
            if (echo)
                put((char)c);
            if (c == '\r')
                command();
            else if (c == '\b' || c == 0x7F) {
                if (len)
                    len--;
            } else if (len < sizeof line - 1)
                line[len++] = (char)c;
            break;
        case DIALING:
            if (c >= 0) {               /* any key aborts the call */
                hangup();
                say("NO CARRIER");
            } else {
                /* Our 980 Hz mark is already on. Go online after a steady V.21
                 * answer mark (1650 Hz). A multi-mode answerer also sends 1800 Hz
                 * (V.32 AA): inside the carrier band but it decodes as space. */
                if (!(carrier && level))
                    mark_since = now;
                if (now - mark_since >= MARK_HOLD)
                    online();
            }
            break;
        case ONLINE:
            if (c >= 0) {
                plus = c == '+' && (plus || now - since >= GUARD) ? plus + 1 : 0;
                since = now;
                /* shortcut: no flow control (J1 has no RTS/CTS), bytes past the
                 * 64-byte queue are dropped; add RTS/CTS if pastes must survive */
                line_put((uint8_t)c);
            } else if (plus == 3 && now - since >= GUARD) {
                plus = 0;
                mode = COMMAND;
                say("OK");
            }
            if (TXIF && (c = line_get()) >= 0)
                TXREG = (uint8_t)c;
            break;
        }

        if (tx_on && now - sent >= SEC) {    /* test data, whether or not we hear the remote */
            sent = now;
            for (const char *s = TEST_MSG; *s; s++)
                line_put((uint8_t)*s);
        }

        if (mode == ONLINE && !carrier) {  /* stay off-hook, keep 980 Hz on */
            say("NO CARRIER");
            mode = DIALING;
            mark_since = now;
        }
    }
}
