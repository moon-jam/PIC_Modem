/* Bench test: listen only. Off-hook with our transmitter off; once a second, a histogram of
 * the frequencies the receiver hears (same bands and report line as test/rxdiag.c):
 *   <700 n | 980 n | 1.3k n | MARK n | SPACE n | 2.2k n | IGNORED n | CD x
 * The "980" band is 700-1300 Hz and "1.3k" is 1300-1500 Hz, so a 1300 Hz tone splits between them.
 * Used to see what the commercial modem sends in a given mode (e.g. V.23 1300 Hz / 390 Hz).
 *
 * Build (from build/listen):
 *   xc8-cc -mcpu=18F4520 -mdfp=<DFP> -Os ../../test/listen.c ../../test/modem_diag.c -o listen.elf
 */
#include <xc.h>
#include <stdint.h>
#include "../src/modem.h"

extern volatile uint8_t tx_on;      /* test/modem_diag.c: send our 980/1180 Hz tone */

#pragma config OSC = HSPLL, FCMEN = OFF, IESO = OFF, PWRT = ON, WDT = OFF
#pragma config PBADEN = OFF, CCP2MX = PORTC, MCLRE = ON, LVP = OFF, XINST = OFF

#define HOOK    LATCbits.LATC0
#define LED_OH  LATDbits.LATD0
#define TEST_MSG "HELLO FROM PIC\r\n"

extern volatile uint16_t rx_hist[7];

static const char *const label[7] = {
    "<700 ", " | 980 ", " | 1.3k ", " | MARK ", " | SPACE ", " | 2.2k ", " | IGNORED "
};

static void put(char c)
{
    while (!TXIF)
        ;
    TXREG = c;
}

static void puts_(const char *s)
{
    while (*s)
        put(*s++);
}

static void putu(uint16_t v)
{
    char b[5];
    uint8_t i = 0;
    do
        b[i++] = (char)('0' + v % 10);
    while (v /= 10);
    while (i)
        put(b[--i]);
}

void main(void)
{
    uint16_t h[7], now = 0, report = 0;
    uint8_t last = 0, cd;
    int16_t c;

    ADCON1 = 0x0E;      /* same port setup as src/main.c */
    LATA = LATB = LATC = LATD = LATE = 0;
    TRISA = 0x01;
    TRISB = 0xC0;
    TRISC = 0xFA;
    TRISD = 0x00;
    TRISE = 0x00;

    SPBRGH = 1041 >> 8; /* 9600 baud */
    SPBRG = 1041 & 0xFF;
    BAUDCON = 0x08;
    TXSTA = 0x24;
    RCSTA = 0x90;
    modem_init();

    HOOK = LED_OH = 1;
    tx_on = 0;
    puts_("\r\nLISTEN: off-hook, transmitter off\r\n");

    for (;;) {
        uint8_t t = ticks;
        now += (uint8_t)(t - last);
        last = t;

        if (OERR)
            CREN = 0, CREN = 1;
        if (RCIF)
            (void)RCREG;                /* ignore keys */

        if ((c = line_get()) >= 0)      /* decoded from the remote */
            put((char)c);

        if (now - report >= BAUD) {     /* once a second */
            report += BAUD;
            GIE = 0;
            for (uint8_t i = 0; i < 7; i++)
                h[i] = rx_hist[i], rx_hist[i] = 0;
            cd = carrier;
            GIE = 1;
            puts_("\r\n");
            for (uint8_t i = 0; i < 7; i++) {
                puts_(label[i]);
                putu(h[i]);
            }
            puts_(" | CD ");
            put((char)('0' + cd));
            puts_("\r\n");
        }
    }
}
