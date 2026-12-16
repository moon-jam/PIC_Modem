/* Bench test: 156.25 kHz, 50% duty square wave on RC2 (CCP1). Nothing else runs.
 *
 * Fosc = 10 MHz crystal x4 PLL = 40 MHz, TMR2 prescale 1:1.
 * PWM period = (PR2 + 1) * 4 / Fosc. PR2 = 63 -> 64 * 100 ns = 6.4 us = 156.25 kHz,
 * the same PWM frequency the modem firmware uses for its FSK output.
 * 10-bit duty = 50% of 4 * (PR2 + 1) = 128 -> CCPR1L = 32, DC1B = 0.
 */
#include <xc.h>

#pragma config OSC = HSPLL, FCMEN = OFF, IESO = OFF, PWRT = ON, WDT = OFF
#pragma config PBADEN = OFF, CCP2MX = PORTC, MCLRE = ON, LVP = OFF, XINST = OFF

#define PR2_VAL  63
#define DUTY     (2 * (PR2_VAL + 1))       /* 50% of the 4 * (PR2 + 1) steps */

void main(void)
{
    LATC = 0;                   /* RC0 HOOK low: relay stays released */
    LATD = 0;                   /* LEDs off */
    TRISCbits.TRISC0 = 0;
    TRISDbits.TRISD0 = 0;
    TRISDbits.TRISD1 = 0;

    PR2 = PR2_VAL;
    CCPR1L = DUTY >> 2;
    CCP1CON = 0x0C | ((DUTY & 3) << 4);  /* PWM mode + duty LSBs */
    TMR2 = 0;
    T2CON = 0x04;               /* TMR2 on, prescale 1:1, postscale 1:1 */
    TRISCbits.TRISC2 = 0;       /* RC2 drives the PWM */

    for (;;)
        ;
}
