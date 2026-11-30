@echo off
setlocal EnableExtensions DisableDelayedExpansion
title Jam gratis BitChord + ytm-rs
cd /d "%~dp0"

if not exist "servidor.exe" goto falta
if not exist "puente.exe" goto falta

taskkill /im servidor.exe /f >nul 2>&1
taskkill /im puente.exe /f >nul 2>&1
taskkill /im cloudflared.exe /f >nul 2>&1

if exist "cloudflared.exe" goto tiene_tunel
echo Descargando cloudflared, solo la primera vez...
powershell -NoProfile -Command "$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'; [Net.ServicePointManager]::SecurityProtocol='Tls12'; iwr 'https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe' -OutFile 'cloudflared.tmp' -UseBasicParsing; Move-Item 'cloudflared.tmp' 'cloudflared.exe' -Force"
if errorlevel 1 goto error

:tiene_tunel
set "PORT="
echo Buscando puertos libres...
for /f %%p in ('powershell -NoProfile -Command "$l = New-Object Net.Sockets.TcpListener([Net.IPAddress]::Any, 0); $l.Start(); $l.LocalEndpoint.Port; $l.Stop()"') do set "PORT=%%p"
if not defined PORT goto error
echo Iniciando el servidor en el puerto %PORT%...
start "Servidor - NO CERRAR" /min cmd /k servidor.exe
powershell -NoProfile -Command "foreach ($i in 1..20) { try { if ((irm ('http://127.0.0.1:' + $env:PORT + '/healthz') -TimeoutSec 3).ok) { exit 0 } } catch {}; Start-Sleep 1 }; exit 1"
if errorlevel 1 goto error

echo Abriendo el tunel...
if exist "tunel.log" del "tunel.log"
start "Tunel - NO CERRAR" /min cmd /k cloudflared.exe tunnel --url http://127.0.0.1:%PORT% --logfile tunel.log
powershell -NoProfile -Command "foreach ($i in 1..60) { if (Test-Path 'tunel.log') { $m = Select-String -Path 'tunel.log' -Pattern 'https://[a-z0-9]+(-[a-z0-9]+)+\.trycloudflare\.com' | Select-Object -First 1; if ($m) { Set-Content 'url.txt' $m.Matches[0].Value -Encoding ascii; exit 0 } }; Start-Sleep 1 }; exit 1"
if errorlevel 1 goto error
set /p URL=<url.txt
<nul set /p "=%URL%" | clip

echo.
echo =====================================================
echo  URL para el celular, ya copiada en la PC:
echo  %URL%
echo =====================================================
echo 1. Pasa esa URL a tu celular, por ejemplo por WhatsApp.
echo 2. Espera unos segundos. En BitChord abre Listen Together.
echo 3. Pon la URL en la casilla del servidor.
echo 4. Crea la sala y pon una cancion.
echo La URL cambia cada vez que ejecutas este archivo.
echo.

:pedir_codigo
set "CODIGO="
set /p "CODIGO=Codigo de la sala: "
powershell -NoProfile -Command "if (($env:CODIGO -replace '[ -]','') -match '^[A-Za-z0-9]{6}$') { exit 0 } else { exit 1 }"
if errorlevel 1 goto codigo_malo
for /f "delims=" %%c in ('powershell -NoProfile -Command "($env:CODIGO -replace '[ -]','').ToUpper().Replace('O','0').Replace('I','1').Replace('L','1')"') do set "CODIGO=%%c"

:esperar_cierre
tasklist /fi "imagename eq ytm-rs.exe" 2>nul | find /i "ytm-rs.exe" >nul
if errorlevel 1 goto cerrado
echo Cierra ytm-rs por completo, tambien el icono junto al reloj.
pause
goto esperar_cierre
:cerrado

set "BPORT="
for /f %%p in ('powershell -NoProfile -Command "$l = New-Object Net.Sockets.TcpListener([Net.IPAddress]::Loopback, 0); $l.Start(); $l.LocalEndpoint.Port; $l.Stop()"') do set "BPORT=%%p"
if not defined BPORT goto error
start "Puente - NO CERRAR" cmd /k puente.exe -server http://127.0.0.1:%PORT% -listen 127.0.0.1:%BPORT% -codigo %CODIGO%

set "YTM=%LOCALAPPDATA%\Programs\ytm-rs\ytm-rs.exe"
if not exist "%YTM%" set "YTM=%ProgramFiles%\ytm-rs\ytm-rs.exe"
if exist "%YTM%" goto abrir
echo No encontre ytm-rs. Arrastra ytm-rs.exe a esta ventana y pulsa Enter.
set "YTM="
set /p "YTM=Ruta: "
if not defined YTM goto error
set "YTM=%YTM:"=%"
if not exist "%YTM%" goto error
:abrir
set "YTM_JAM_SERVER=ws://127.0.0.1:%BPORT%"
timeout /t 2 /nobreak >nul
start "" "%YTM%"
echo.
echo LISTO. En ytm-rs entra a Listen together, escribe AAAAAA
echo y pulsa UNIRSE. No pulses crear sala.
echo.
echo Cuando termines, pulsa una tecla aqui para apagar todo.
pause >nul
taskkill /im cloudflared.exe /f >nul 2>&1
taskkill /im servidor.exe /f >nul 2>&1
taskkill /im puente.exe /f >nul 2>&1
exit /b

:codigo_malo
echo El codigo debe tener 6 letras o numeros.
goto pedir_codigo
:falta
echo Falta un archivo. Extrae TODO el zip antes de ejecutar.
goto fin
:error
echo.
echo Algo fallo. Manda una foto del error.
taskkill /im cloudflared.exe /f >nul 2>&1
taskkill /im servidor.exe /f >nul 2>&1
:fin
pause
