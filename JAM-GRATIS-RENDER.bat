@echo off
setlocal EnableExtensions DisableDelayedExpansion
title Jam gratis BitChord + ytm-rs (Render)
cd /d "%~dp0"

rem ===== PON AQUI TU URL FIJA DE RENDER (sin / al final) =====
set "URL=https://TU-SERVICIO.onrender.com"
rem ===========================================================

if not exist "puente.exe" goto falta
echo %URL%| find "TU-SERVICIO" >nul
if not errorlevel 1 goto sin_url

taskkill /im puente.exe /f >nul 2>&1

echo Despertando el servidor en Render, puede tardar hasta 1 minuto...
set "SRV=%URL%"
powershell -NoProfile -Command "foreach ($i in 1..40) { try { if ((irm ($env:SRV + '/healthz') -TimeoutSec 10).ok) { exit 0 } } catch {}; Start-Sleep 2 }; exit 1"
if errorlevel 1 goto error
<nul set /p "=%URL%" | clip

echo.
echo =====================================================
echo  URL FIJA para el celular, ya copiada en la PC:
echo  %URL%
echo =====================================================
echo 1. En BitChord abre Listen Together.
echo 2. Pon esa URL en la casilla del servidor (solo la primera vez).
echo 3. Crea la sala y pon una cancion.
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
start "Puente - NO CERRAR" cmd /k puente.exe -server %URL% -listen 127.0.0.1:%BPORT% -codigo %CODIGO%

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
echo Cuando termines, pulsa una tecla aqui para apagar el puente.
pause >nul
taskkill /im puente.exe /f >nul 2>&1
exit /b

:codigo_malo
echo El codigo debe tener 6 letras o numeros.
goto pedir_codigo
:sin_url
echo Edita este archivo y cambia TU-SERVICIO.onrender.com por tu URL real de Render.
goto fin
:falta
echo Falta puente.exe. Extrae TODO el zip antes de ejecutar.
goto fin
:error
echo.
echo Algo fallo. Manda una foto del error.
taskkill /im puente.exe /f >nul 2>&1
:fin
pause
