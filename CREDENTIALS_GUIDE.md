# MedoVPN Bridge - Credentials Guide

## Overview
This project has been updated from the monolithic `medovpn-bridge.go` to a modular codebase with multiple files. **NO CREDENTIALS ARE HARDCODED IN THE SOURCE CODE** - this is intentional and secure.

## How Credentials Work

### 1. Environment Variables (Recommended for Development)
Set these environment variables before running the application:
```bash
# Windows PowerShell
$env:GAS_SCRIPT_URL = "https://script.google.com/macros/s/YOUR_SCRIPT_ID/exec"
$env:GAS_AUTH_KEY = "your_auth_key_here"

# Linux/Mac
export GAS_SCRIPT_URL="https://script.google.com/macros/s/YOUR_SCRIPT_ID/exec"
export GAS_AUTH_KEY="your_auth_key_here"
```

### 2. Settings File (Recommended for Production)
The application saves credentials to: `medofront-settings.json`
- This file is automatically created when you configure the app through the GUI
- **This file is in .gitignore and should NEVER be committed to Git**
- Location: User's state directory (see below)

### 3. GUI Configuration (User-Friendly)
- Run `medofront-bridge.exe`
- Open the control panel (opens automatically at http://127.0.0.1:5560)
- Enter your credentials in the web interface
- Click "Save" - credentials are stored in `medofront-settings.json`

## Default Settings File Locations

### Windows
```
%APPDATA%\MedoFront\medofront-settings.json
```

### Linux
```
~/.config/medofront/medofront-settings.json
```

### macOS
```
~/Library/Application Support/MedoFront/medofront-settings.json
```

## Required Credentials

### Google Apps Script (GAS)
- **GASURL**: Your deployed Apps Script web app URL
  - Format: `https://script.google.com/macros/s/{SCRIPT_ID}/exec`
  - Must end with `/exec`
  - Obtained from: Apps Script > Deploy > New deployment > Web app
- **AuthKey**: Your authentication key for the Apps Script relay
  - Set in `Code.gs` as the `AUTH_KEY` constant
  - Used to authenticate requests to your relay

### Cloudflare Worker (Optional)
- **WorkerURL**: Your Cloudflare Worker URL
- **WorkerKey**: Authentication key for the Worker
- **CloudflareAccountID**: Your Cloudflare account ID
- **CloudflareWorkerName**: Name of your deployed worker
- **CloudflareAPIToken**: API token for Cloudflare API access

## Security Notes

1. ✅ **Source code is credential-free**: All default values are empty strings
2. ✅ **Settings file is gitignored**: Your credentials won't be accidentally committed
3. ✅ **Environment variables are secure**: They're not stored in files
4. ✅ **GUI masks secrets**: The web interface doesn't expose credentials to logs
5. ⚠️ **Never commit settings files**: Double-check before pushing

## For Developers

### Code Structure
- `main.go`: Application entry point, reads env vars
- `settings.go`: Settings management and persistence
- `server.go`: GUI server and API endpoints
- Credentials are loaded in this order:
  1. Environment variables (`GAS_SCRIPT_URL`, `GAS_AUTH_KEY`)
  2. Saved settings file (`medofront-settings.json`)
  3. GUI form submission

### Testing Without Credentials
Some features work without credentials:
- Certificate generation: `medofront-bridge.exe -generate-cert`
- Standalone mode: Fronting without relay (limited functionality)
- Domain fronting tests: Can probe fronting profiles

### Finding Your Credentials
If you've previously run the app on another machine, your credentials are in:
1. The old machine's settings file (see locations above)
2. Your Google Apps Script project (for the AUTH_KEY in Code.gs)
3. Your Cloudflare Worker dashboard (for Worker credentials)

## Migration Notes

This version (2.2.10+) has these improvements over the old monolithic version:
- ✅ Modular codebase split into logical files
- ✅ Better credential management
- ✅ Standalone mode support
- ✅ Network monitoring
- ✅ DNS relay capabilities
- ✅ Comprehensive testing suite
- ✅ Usage tracking and limits

The old `medovpn-bridge.go` is replaced by multiple specialized files for better maintainability.
