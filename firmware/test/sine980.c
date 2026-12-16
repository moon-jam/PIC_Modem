/* Bench test: 156.25 kHz PWM on RC2 (CCP1) whose duty follows a 980 Hz sine.
 * Low-pass RC2 (the board's TX filter) to get the tone. Nothing else runs.
 *
 * Same method as the modem's FSK output (src/modem.c), with the tone always on:
 * Fosc = 40 MHz, PR2 = 63 -> PWM 10 MHz / 64 = 156.25 kHz, 8-bit duty (0..255 of 256).
 * The TMR2 1:8 postscaler interrupts at FS = 19531.25 Hz. Each interrupt adds STEP
 * to a 16-bit phase accumulator and loads sine[phase >> 8] as the next duty.
 * STEP(980) = 3288 -> 3288 * FS / 65536 = 979.9 Hz, about 20 samples per cycle.
 * Duty swings 1..255 around 128 (50%).
 */
#include <xc.h>
#include <stdint.h>
#include "../src/sine.h"

#pragma config OSC = HSPLL, FCMEN = OFF, IESO = OFF, PWRT = ON, WDT = OFF
#pragma config PBADEN = OFF, CCP2MX = PORTC, MCLRE = ON, LVP = OFF, XINST = OFF

#define FS      19531.25
#define STEP(f) ((uint16_t)((f) * 65536.0 / FS + 0.5))
#define TONE    980

static uint16_t phase;

void __interrupt() isr(void)
{
    TMR2IF = 0;
    phase += STEP(TONE);
    uint8_t d = sine[phase >> 8];
    CCPR1L = d >> 2;
    CCP1CON = 0x0C | (d << 4 & 0x30);   /* PWM mode + duty LSBs */
}

void main(void)
{
    LATC = 0;                   /* RC0 HOOK low: relay stays released */
    LATD = 0;                   /* LEDs off */
    TRISCbits.TRISC0 = 0;
    TRISDbits.TRISD0 = 0;
    TRISDbits.TRISD1 = 0;

    PR2 = 63;
    CCPR1L = 128 >> 2;          /* start at 50% */
    CCP1CON = 0x0C;
    TMR2 = 0;
    T2CON = 0x3C;               /* TMR2 on, prescale 1:1, postscale 1:8 */
    TRISCbits.TRISC2 = 0;       /* RC2 drives the PWM */

    TMR2IE = 1;
    PEIE = 1;
    GIE = 1;

    for (;;)
        ;
}
