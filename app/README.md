# ModemMusic

透過 PIC modem 的 V.21 連線（300 bit/s，約每秒 30 個字元）傳音樂。

- 伺服端：商用 modem（`ATA` 應答）。三種送法：
  - **旋律**（預設）：MP3、WAV、FLAC 抓出主旋律，MIDI 檔取主旋律那個樂器的最高音，邊傳邊播。
  - **整首歌**（`--full`）：每個音都送，邊傳邊播，但要先緩衝到之後不會斷。MIDI 檔的每個樂器都送；MP3、WAV、FLAC 先轉成 MIDI（和 To MIDI 存出來的一樣）再送。
  - **檔案**（`--file`）：傳檔案本身，收完才播。
- 客戶端：PIC modem（`ATD` 撥號）。收到音符就用 Windows 內建的 MIDI 合成器播；收到整個檔案就存檔再播。

## 編譯

```
build.cmd
```

用 Windows 內建的 .NET Framework C# 編譯器，不需要下載任何套件。MP3 用 Windows Media Foundation 解碼，MIDI 用 winmm 播放。

## 視窗版（Windows 和 Mac）

`gui/` 是有視窗的版本（Avalonia），功能和命令列一樣，分成三個分頁：

- **Server**：選商用 modem 的序列埠，按 Answer，選檔案（MP3、WAV、FLAC 或 MIDI），選「Melody」、「Whole song」或「File transfer」和樂器，按 Send。Preview here 在本機先聽會被送出去的內容。
- **Client**：選 PIC 的序列埠，按 Dial；收到的旋律直接播，收到的檔案存到指定資料夾再播。
- **To MIDI**：不用 modem，把 MP3、WAV 或 FLAC 的旋律存成 MIDI 檔。

每一邊上次用的序列埠和存檔資料夾會記住。下面有 log 和狀態列。右邊是連線速度：送出和收到的每秒字元數（和 bit/s）、累計量、線路使用率，以及最近 60 秒的圖（橘色虛線是 V.21 的上限每秒 30 個字元）。數字是在序列埠上算的（含 AT 指令和回應），取 3 秒平均。也可以從命令列直接開始：`ModemMusic --client COM15`、`ModemMusic --server COM13 song.mid --full`（`--full`、`--file` 選送法，`--quit` 結束後關閉視窗，`--log 檔名` 把 log 存檔）。

編譯（第一次會從 nuget.org 下載 Avalonia）：

```
dotnet publish gui/ModemMusic.Gui.csproj -c Release -r win-x64 -o gui/out/win   # Windows：gui/out/win/ModemMusic.exe
sh gui/make-mac-app.sh                                                          # Mac：gui/out/ModemMusic-mac-arm64.tar.gz
```

Mac 上解開後簽章一次就能雙擊開啟：

```
tar xzf ModemMusic-mac-arm64.tar.gz
codesign --force --deep -s - ModemMusic.app
xattr -dr com.apple.quarantine ModemMusic.app   # 從網路或 AirDrop 拿到的才需要
```

Windows 版在這台電腦上用兩個視窗實際通話測過（伺服端送歌、客戶端收到並播完、掛斷）。Mac 版只交叉編譯過，還沒在 Mac 上跑過。

## macOS 命令列版（Apple Silicon）

同一份程式（`ModemMusic.cs`），平台相關的部分在 `ModemMusic.Mac.cs`：MIDI 用 macOS 內建的 General MIDI 合成器（AudioToolbox 的 DLSMusicDevice），MP3 用 ExtAudioFile 解碼，收到的檔案用 `afplay` 播。線上的格式一樣，所以 Mac 和 Windows 可以互相連。

在任何有 .NET 10 SDK 的電腦上交叉編譯（第一次會從 nuget.org 下載 macOS 的 runtime 和 System.IO.Ports，約 70 MB）：

```
dotnet publish mac/ModemMusic.Mac.csproj -c Release -o mac/out
```

輸出是一個約 80 MB 的單一執行檔 `mac/out/ModemMusic`（自帶 runtime，Mac 上不用裝 .NET）。複製到 Mac 後先做一次：

```
chmod +x ModemMusic
xattr -d com.apple.quarantine ModemMusic   # 從網路或 AirDrop 拿到的才需要
codesign -s - -f ModemMusic                # Apple Silicon 的執行檔一定要簽章，ad-hoc 就可以
```

序列埠用 `ls /dev/cu.*` 找，例如 `./ModemMusic client --port /dev/cu.usbserial-A5069RR4`。

Mac 版只在 Windows 上交叉編譯過，還沒有在 Mac 上跑過。

## 使用

先開客戶端（它會一直撥，直到接通），再開伺服端：

```
ModemMusic client --port COM15
ModemMusic server --port COM13 song.mp3
```

伺服端接通後送完一首會再問下一首，直接按 Enter 掛斷。檔名後面加 ` --full` 是整首 MIDI，加 ` --file` 是傳檔案。

| 指令 | 做什麼 |
| --- | --- |
| `server --port COMn [檔案] [--full\|--file] [--prog N] [--init AT指令]` | 應答，送歌。`--prog` 指定樂器（General MIDI 編號，預設 MP3 用長笛 73，MIDI 用檔案裡的）。`--init` 在 `ATA` 前多送一個 AT 指令 |
| `client --port COMn [--out 資料夾]` | 撥號，收歌、播放；收到的檔案存成 `received_檔名` |
| `transcribe song.mp3 [out.mid]` | 不用 modem，把 MP3 的旋律存成 MIDI，並列出音符 |
| `preview song.mp3` | 不用 modem，直接播放會被傳出去的旋律 |

商用 modem 的設定要讓它用 V.21 300 bit/s 應答（目前的 active profile 是 `N0 %B300`）。不要送 `ATZ`：它會載回 stored profile（`N1 %B28800`，自動模式），PIC 只會 V.21。

## 頻寬

300 bit/s 是每秒 30 個字元，所以：

- **旋律**：每個音符 4 個字元（加上每行的開頭和檢查碼，約每秒 6 個音符）。伺服端先算好，丟掉來不及送的音符（30 ms 以下的音、和弦裡較低的音），保證每個音符都在要播之前送到。客戶端先緩衝 4 秒再開始播。MIDI 檔有好幾個樂器時，音軌名稱有 Vocal、Voice、Melody 或 Sing 的那個就是主旋律（人聲音色換成長笛，GM 的人聲起音太慢）；沒有的話，取平均音高最高、而且至少有一成音符的那個樂器。主旋律停 3 秒以上的地方（前奏、間奏）由平均音高最高的那個樂器補上。伴奏的其他樂器不混進來。
- **MP3、WAV、FLAC 轉 MIDI**：單音旋律追蹤（YIN），抓出最明顯的一條旋律。獨奏、清楚的人聲或主旋律效果好。整首混音（人聲加合成器加鼓）YIN 只抓得到很少的音（不到三成的時間有音高）時，改成在頻譜上找泛音加起來最強的音高（E3 到 D6），得到一條大概的旋律。
- **整首歌**（`--full`）：每個音、每個樂器（各自的音色，包括鼓）都送，一個音也不丟。音比頻寬多的時候，伺服端算出最短的緩衝時間，讓每一行都在要播之前送到；客戶端倒數，時間到才開始播，之後一路播完。例如兩個樂器、1173 個音、93 秒的曲子要約 200 秒才傳得完，所以先緩衝約 2 分鐘。錄音（MP3、WAV、FLAC）本身的資料量是 300 bit/s 的 50 倍以上，不可能邊傳邊播，所以整首歌模式先把它轉成 MIDI（單一旋律），再把轉出來的每個音都送出去；要傳錄音檔本身用 `--file`。
- **整個檔案**（`--file`）：每秒約 20 byte 的有效資料，所以 1 MB 要 14 小時左右，只適合很短的片段（例如 10 秒、8 kbit/s 的 MP3 約 10 KB，要 8 分鐘）。收完、檢查 CRC 後才播。

## 線上的格式

PIC 會把收到的 CR/LF 變成 CR LF，所以只送可列印字元，一行一個訊息，以 CR 結尾，最後兩個字元是檢查碼。數字用 64 個符號 `0-9 A-Z a-z - _` 編碼。

| 行 | 內容 |
| --- | --- |
| `H` | 歌的開頭：樂器、緩衝時間、音符數、歌名 |
| `N` | 第一個音的開始時間（10 ms），之後最多 8 個音，每個 24 bit：和前一個音的間隔、長度（各 8 bit，10 ms）、音高（6 bit，MIDI 30–92）、力度（2 bit） |
| `G` | 整首歌的開頭：緩衝時間、音符數、每個 MIDI channel 的音色、歌名 |
| `C` | 整首歌的音：`C` + channel，後面和 `N` 一樣。每行只有一個 channel，所有 channel 的行照第一個音的時間排 |
| `E` | 歌結束 |
| `F` `D` `Z` | 檔案：開頭（檔名、大小、CRC32）、資料（編號 + 45 byte）、結束 |
| `K` `R` | 客戶端回覆：全部收到，或要重送的資料行編號（`R.` 結束） |

檢查碼錯的行直接丟掉：MIDI 少幾個音，檔案則在 `Z` 之後請伺服端重送。
