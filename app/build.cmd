@echo off
rem Build ModemMusic.exe with the C# compiler that ships with Windows (.NET Framework 4).
cd /d %~dp0
"%WINDIR%\Microsoft.NET\Framework64\v4.0.30319\csc.exe" /nologo /optimize /out:ModemMusic.exe ModemMusic.cs
