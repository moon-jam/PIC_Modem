#ifndef V22_H
#define V22_H

/* ITU-T V.22 1200 bit/s calling (originate) modem: DPSK, 600 baud, dibits.
 * We send on the low channel (1200 Hz carrier) and receive the high channel
 * (2400 Hz) from RX_FILT through the ADC. Portable C: no SFRs, so
 * tools/v22sim.c runs this same file on a PC. */

#include <stdint.h>

/* ISR side, called only from the TMR2 interrupt */
uint8_t v22_isr_tx(void);           /* next 8-bit PWM duty, every interrupt (FS) */
void v22_isr_rx(int16_t x);         /* ADC sample minus mid-scale, every 2nd interrupt */

extern volatile uint8_t v22_tx;     /* main: 1 = ISR takes the PWM duty from v22_isr_tx */
extern volatile uint8_t v22_rx;     /* main: 1 = ISR feeds ADC samples to v22_isr_rx */
extern volatile uint8_t v22_cd;     /* main: remote 2400 Hz carrier present (LED_CD) */

/* main side */
enum { V22_OFF, V22_LISTEN, V22_GAP, V22_TRAIN, V22_WAIT, V22_DATA, V22_LOST };

void v22_start(uint16_t now);       /* ATD: listen for a V.22 answerer */
void v22_stop(void);                /* hang up: silence, stop sampling */
uint8_t v22_poll(uint16_t now);     /* run the receiver and handshake; returns the state */
uint8_t v22_put(uint8_t c);         /* queue a byte to send, 0 if full */
int16_t v22_get(void);              /* next received byte, -1 if none */
void v22_flush(void);               /* drop received bytes */

#endif
