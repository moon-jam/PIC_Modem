/* Bench test: what does the PIC's receiver hear?
 * Off-hook at power-up with the 980 Hz V.21 originate mark on nonstop (this is what
 * got the commercial modem to CONNECT 300) and "HELLO FROM PIC" sent every second.
 * Once a second it prints one report line on the UART (9600 8N1):
 *   <700 n | 980 n | 1.3k n | MARK n | SPACE n | 2.2k n | IGNORED n | CD x
 * n = RX_CMP rising-edge periods counted in that frequency band during the last
 * second (see test/modem_diag.c). A clean 1650 Hz carrier gives MARK ~1650.
 * IGNORED counts chatter edges (<417 us after the last kept edge) that the
 * filter drops; periods are measured from kept edges only.
 * CD is the carrier-detect flag (LED_CD). Bytes the receiver decodes are printed
 * as they arrive. UART input is ignored, so typing cannot hang up the call.
 *
 * Build (from build/rxdiag):
 *   xc8-cc -mcpu=18F4520 -mdfp=<DFP> -Os ../../test/rxdiag.c ../../test/modem_diag.c -o rxdiag.elf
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
    tx_on = 1;
    puts_("\r\nRXDIAG: off-hook, 980 Hz on\r\n");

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
            for (const char *s = TEST_MSG; *s; s++)
                line_put((uint8_t)*s);
        }
    }
}
