@echo off
setlocal EnableDelayedExpansion

REM Pull KubeZhiwei embedded middleware subchart images (PostgreSQL / Valkey / RustFS) and save as offline tar.gz.
REM Usage:
REM   scripts\build-deps-images.bat <amd|arm> [registry|--upstream]

set "ARCH=%~1"
set "REG_ARG=%~2"
set "EXTRA=%~3"

if not "%EXTRA%"=="" goto :usage

if "%ARCH%"=="amd" (
    set "PLATFORM=linux/amd64"
    goto :check_reg
)
if "%ARCH%"=="arm" (
    set "PLATFORM=linux/arm64"
    goto :check_reg
)
goto :usage

:check_reg
if "%REG_ARG%"=="" set "REG_ARG=ghcr.io/yunzck8s"
if "%REG_ARG%"=="--upstream" (
    set "REG_FLAG=--upstream"
) else (
    set "REG_FLAG=--registry=%REG_ARG%"
)

for %%I in ("%~dp0..") do set "ROOT=%%~fI"
set "OUT_DIR=%ROOT%\dist"
set "OUT_NAME=kubea-deps-images-%ARCH%64.tar.gz"
set "OUT=%OUT_DIR%\%OUT_NAME%"
if not exist "%OUT_DIR%" mkdir "%OUT_DIR%"

set "SAVE_LIST="
for /f "usebackq tokens=1,2,3" %%A in (`node "%ROOT%\scripts\helm-images.mjs" --format=tsv "%REG_FLAG%"`) do (
    echo [%%A] Pulling %%B [%PLATFORM%] ...
    call docker pull --platform "%PLATFORM%" "%%B"
    if errorlevel 1 exit /b 1
    if not "%%B"=="%%C" (
        echo   Tagging -^> %%C
        call docker tag "%%B" "%%C"
        if errorlevel 1 exit /b 1
    )
    set "SAVE_LIST=!SAVE_LIST! %%C"
)

if "%SAVE_LIST%"=="" (
    echo ERROR: No middleware images resolved from helm-images.mjs 1>&2
    exit /b 1
)

set "GZIP_EXE="
where gzip >nul 2>nul
if %ERRORLEVEL% equ 0 (
    set "GZIP_EXE=gzip"
) else if exist "C:\Program Files\Git\usr\bin\gzip.exe" (
    set "GZIP_EXE=C:\Program Files\Git\usr\bin\gzip.exe"
)

echo Packaging middleware images to %OUT% ...
if defined GZIP_EXE (
    call docker save !SAVE_LIST! | "%GZIP_EXE%" > "%OUT%"
    if errorlevel 1 exit /b 1
) else (
    set "TMP_TAR=%OUT%.tmp.tar"
    call docker save -o "!TMP_TAR!" !SAVE_LIST!
    if errorlevel 1 (
        if exist "!TMP_TAR!" del /f /q "!TMP_TAR!"
        exit /b 1
    )
    powershell -NoProfile -Command "$ErrorActionPreference='Stop'; $in=[IO.File]::OpenRead('!TMP_TAR!'); try { $out=[IO.File]::Create('%OUT%'); try { $gz=New-Object IO.Compression.GZipStream($out,[IO.Compression.CompressionMode]::Compress); try { $in.CopyTo($gz) } finally { $gz.Dispose() } } finally { $out.Dispose() } } finally { $in.Dispose() }"
    set "PS_ERR=!ERRORLEVEL!"
    if exist "!TMP_TAR!" del /f /q "!TMP_TAR!"
    if !PS_ERR! neq 0 exit /b !PS_ERR!
)

for /f "usebackq delims=" %%S in (`powershell -NoProfile -Command "$b=(Get-Item -LiteralPath '%OUT%').Length; if($b -ge 1GB){'{0:N1}G' -f ($b/1GB)}elseif($b -ge 1MB){'{0:N1}M' -f ($b/1MB)}elseif($b -ge 1KB){'{0:N1}K' -f ($b/1KB)}else{'{0}B' -f $b}"`) do set "HUMAN_SIZE=%%S"
echo Done: %OUT% [%HUMAN_SIZE%]
echo   Load on target host: docker load -i %OUT_NAME%
exit /b 0

:usage
echo Usage: %~nx0 ^<amd^|arm^> [registry^|--upstream] 1>&2
exit /b 1
