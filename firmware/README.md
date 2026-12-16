# PIC modem 韌體

PIC18F4520 上的 V.21 300 baud 主叫端 modem。電腦用 UART（9600 8N1）下 AT 指令。

## 指令

```
make              # 編譯，輸出 build/modem.hex，印出程式和 RAM 用量
make check        # 在 gpsim 模擬的 PIC18F4520 上跑一整通電話，並檢查大小和 ISR 時間
make connect      # 開一個 PICkit 3 的 Boost session，之後 flash 比較快
make flash        # 燒錄（有 session 就用 session）
make erase        # 清空晶片
make disconnect   # 關掉 Boost session
make monitor      # 用 screen 開 USB 序列埠，9600 baud
```

板子由 J1（CH340）供電時直接燒。只接 PICkit 時加 `POWER=-W5.0`，讓 PICkit 供電。序列埠找不到時用 `make monitor PORT=/dev/cu.xxx`。

需要的工具：XC8 v4.00、PIC18Fxxxx DFP 1.8.178、MPLAB IPE v6.20、gpsim（`brew install gpsim`）。

## AT 指令

| 指令 | 做什麼 |
| --- | --- |
| `AT` | 回 `OK` |
| `ATD...` | 摘機，等對方 1650 Hz 載波，送出 980 Hz 載波 0.5 秒後回 `CONNECT 300`。30 秒沒載波回 `NO CARRIER`。號碼會被忽略，因為線路直接接到對方 modem |
| `ATH` | 掛機 |
| `ATO` | 從指令模式回到資料模式 |
| `ATE0` `ATE1` | 關閉或打開回顯 |
| `ATZ` | 掛機並打開回顯 |
| `+++` | 資料模式中，前後各停 1 秒，回到指令模式（線路不斷） |

對方載波消失超過 20 ms 就掛機，並回 `NO CARRIER`。

## 怎麼運作

| 功能 | 腳位 | 做法 |
| --- | --- | --- |
| 送出 FSK | RC2 CCP1 | TMR2 跑 156 kHz、8 bit 的 PWM。postscaler 每 8 個週期中斷一次（19.5 kHz），用 16 bit 相位累加器查 256 點正弦表。mark 980 Hz，space 1180 Hz |
| 接收 FSK | RC1 CCP2 | 比較器每個上升緣觸發 TMR1 capture。相鄰兩次的差就是一個週期，比 1750 Hz 長算 mark，短算 space。1500 到 2000 Hz 以外的週期（2100 Hz 應答音、雜訊）不算 |
| 載波偵測 | RD1 LED_CD | 連續 255 個有效週期（約 150 ms）才算有載波 |
| 摘機 | RC0 HOOK、RD0 LED_OH | 拉高 RC0 讓 Q1 吸合 K1 |
| 電腦 | RC6 RC7 | EUSART 9600 baud |
| 保留 | RA0 AN0 | RX_FILT，之後可以改用 ADC 解調 |

300 baud 的 bit 時間也由同一個中斷產生：每次加 1007 到 16 bit 累加器，溢位一次就是一個 bit（300.1 baud）。中斷和主迴圈只透過兩個 64 byte 的 queue 交換資料，每個 index 只有一方會寫。

## 驗證和優化

`make check` 用 `tools/check.py` 產生 gpsim 腳本，把 `build/modem.hex` 放進模擬的 PIC18F4520，然後模擬：

- 電腦從 RC7 送出 AT 指令；
- 對方 modem 在 RC1 送出 2100 Hz 應答音、1650 Hz 載波和 FSK 資料 `Hi`。

它記錄 TXREG、LATC、LATD 和 CCPR1L 的每一次寫入，再檢查下面幾件事：

- 電腦收到的每一個回應；
- 摘機和 LED 的時間；
- 從 PWM duty 量出來的 mark 和 space 頻率；
- 從 PWM 解回來的資料是否等於電腦打的字；
- 每一種 ISR 路徑的週期數；
- 程式和 RAM 是否在預算內。

改壞韌體時 check 要會失敗，以下三種都試過：mark 改成 1000 Hz、有效頻率範圍放寬到 2200 Hz、RX 組 byte 時移錯位，三種都會 FAIL。

XC8 各優化等級的量測結果（`make OPT=-Ox check`）：

| OPT | 程式 (bytes) | RAM (bytes) | ISR 最長 (cycles) | ISR 平均 (cycles) |
| --- | --- | --- | --- | --- |
| -O0 | 2730 | 223 | 170 | 97 |
| -O1 | 1992 | 223 | 136 | 79 |
| -O2 | 1950 | 223 | 132 | 76 |
| -O3 | 1784 | 223 | 129 | 73 |
| -Os | 1698 | 223 | 129 | 73 |

預設用 `-Os`，因為它在大小和速度上都是最好的。ISR 最長 129 cycles，取樣間隔是 512 cycles，所以最差情況也只佔 25% 的 CPU。

模擬沒有涵蓋類比電路（濾波器、hybrid、比較器的雜訊）和真的 PICkit 燒錄，這兩件事要接上板子才能驗證。
