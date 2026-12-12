@echo off
setlocal
pushd "%~dp0"
set "SOL_PYTHON="
where py >nul 2>nul
if not errorlevel 1 (
    py -3 -c "import sys; assert sys.version_info >= (3, 10)" >nul 2>nul
    if not errorlevel 1 set "SOL_PYTHON=py -3"
)
if not defined SOL_PYTHON (
    where python >nul 2>nul
    if not errorlevel 1 (
        python -c "import sys; assert sys.version_info >= (3, 10)" >nul 2>nul
        if not errorlevel 1 set "SOL_PYTHON=python"
    )
)
if defined SOL_PYTHON (
    %SOL_PYTHON% app.py %*
    goto :finished
)
if exist "%USERPROFILE%\.dsh\dsh-runtimes\dsh-primary-runtime\dependencies\python\python.exe" (
    "%USERPROFILE%\.dsh\dsh-runtimes\dsh-primary-runtime\dependencies\python\python.exe" app.py %*
    goto :finished
)
echo Python 3.10+ was not found. Install Python and run this file again.
:finished
popd
pause
