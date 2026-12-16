#include <xc.h>
#include <stdint.h>
#include "modem.h"
#include "v22.h"

#pragma config OSC = HSPLL, FCMEN = OFF, IESO = OFF, PWRT = ON, WDT = OFF
#pragma config PBADEN = OFF, CCP2MX = PORTC, MCLRE = ON, LVP = OFF, XINST = OFF

#define SEC        BAUD             /* ticks per second */
#define GUARD      SEC              /* silence around +++ */
#define DIAL_WAIT  (30 * SEC)       /* ATD gives up without remote carrier */
#define HANDSHAKE  (SEC / 2)        /* our carrier runs this long before CONNECT */

#define HOOK    LATCbits.LATC0
#define LED_OH  LATDbits.LATD0

static enum { COMMAND, DIALING, ONLINE } mode;
static uint16_t now, since;         /* in ticks; since = start of the current wait */
static uint8_t echo = 1, plus, len;
static char line[32];

/* Data mode is line-buffered: typed text is collected in msg and goes to the
 * line, followed by CR LF, only when Return is pressed (or msg fills up). */
#define MSG_MAX 62                  /* text + CR LF fits the 64-byte TX queue */
static char msg[MSG_MAX + 2];
static uint8_t mlen, msend, msent;  /* msend != 0: msg[msent..msend) still to queue */
static uint8_t rx_last;             /* last byte received from the line */

/* ATD listens for both answerers: a V.21 one (1650 Hz) or a V.22 one (2400 Hz
 * unscrambled binary 1). Whichever shows up first decides the call. */
static uint8_t v22, v22_state;      /* v22: this call is V.22 at 1200 bit/s */

static uint8_t lput(uint8_t c)
{
    return v22 ? v22_put(c) : line_put(c);
}

static int16_t lget(void)
{
    return v22 ? v22_get() : line_get();
}

static uint8_t connected(void)
{
    return v22 ? v22_state == V22_DATA : tx_on && carrier;
}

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
    v22_stop();
    v22 = 0;
    CCP2IE = 1;                     /* V.21 receiver back on */
    HOOK = LED_OH = 0;
    mode = COMMAND;
    mlen = msend = msent = 0;
}

static void online(void)
{
    line_flush();
    v22_flush();
    say(v22 ? "CONNECT 1200" : "CONNECT 300");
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
            mode = DIALING;
            since = now;
            v22_start(now);
            return;
        case 'o':
            if (!connected())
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

    for (;;) {
        uint8_t t = ticks;
        now += (uint8_t)(t - last);
        last = t;

        v22_state = v22_poll(now);

        if (OERR)
            CREN = 0, CREN = 1;
        c = RCIF ? RCREG : -1;

        switch (mode) {
        case COMMAND:
            if (c < 0)
                break;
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
            } else if (v22) {               /* V.22 handshake runs in v22_poll */
                if (v22_state == V22_DATA)
                    online();
            } else if (!tx_on) {
                if (carrier) {              /* V.21 answerer */
                    v22_stop();
                    tx_on = 1, since = now;
                } else if (v22_state >= V22_GAP && v22_state != V22_LOST)
                    v22 = 1, CCP2IE = 0;    /* V.22 answerer (its USB1 was heard): V.21 RX off, saves ISR time */
                else if (now - since >= DIAL_WAIT) {
                    hangup();
                    say("NO CARRIER");
                }
            } else if (now - since >= HANDSHAKE)
                online();
            break;
        case ONLINE:
            if (msend) {                    /* queue the finished line as room frees up */
                while (msent < msend && lput((uint8_t)msg[msent]))
                    msent++;
                if (msent == msend)
                    mlen = msend = msent = 0;
            }
            if (c == '\n')                  /* LF of a CR LF terminal: Return is CR */
                c = -1;
            if (c >= 0) {
                plus = c == '+' && (plus || now - since >= GUARD) ? plus + 1 : 0;
                since = now;
                if (msend) {
                    /* shortcut: no flow control (J1 has no RTS/CTS), so keys typed
                     * while the last line is still queueing are dropped */
                    if (echo)
                        put('\a');
                } else if (c == '\b' || c == 0x7F) {
                    if (mlen) {
                        mlen--;
                        if (echo)
                            put('\b'), put(' '), put('\b');
                    }
                } else {
                    if (c != '\r')
                        msg[mlen++] = (char)c;
                    if (echo)
                        put((char)c);
                    if (c == '\r' || mlen == MSG_MAX) {
                        if (echo) {         /* full buffer sends without Return */
                            if (c != '\r')
                                put('\r');
                            put('\n');
                        }
                        msg[mlen++] = '\r';
                        msg[mlen++] = '\n';
                        msend = mlen;
                    }
                }
            } else if (plus == 3 && now - since >= GUARD) {
                plus = 0;
                if (!msend && mlen >= 3 && msg[mlen - 1] == '+' && msg[mlen - 2] == '+'
                    && msg[mlen - 3] == '+')
                    mlen -= 3;              /* the +++ is not part of the message */
                mode = COMMAND;
                say("OK");
            }
            if (TXIF && (c = lget()) >= 0) {
                /* The remote may end lines with CR, LF or CR LF: show each as
                 * one CR LF, so received lines never overwrite each other. */
                if (c == '\r' || (c == '\n' && rx_last != '\r'))
                    put('\r'), put('\n');
                else if (c != '\n')
                    TXREG = (uint8_t)c;
                rx_last = (uint8_t)c;
            }
            break;
        }

        if ((tx_on && !carrier) || (v22 && v22_state == V22_LOST)) {
            hangup();
            say("NO CARRIER");
        }
    }
}
