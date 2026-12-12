<#
.SYNOPSIS
  Creates a local Ubuntu VM with Passify installed, using Multipass (Hyper-V).

.DESCRIPTION
  1. Builds a release (scripts/release.sh) unless -Binary points at one.
  2. Launches Ubuntu 24.04 with the given size.
  3. Copies passifyd, scripts/install.sh and a fresh API token into it,
     then runs install.sh (Docker + systemd units).
  The token is kept in data\vm\<name>.token so the panel and passify-mcp
  can sign in. Re-running against an existing VM only reinstalls Passify.

  With -AgentServer and -AgentToken (from Servers -> Add server on an
  existing Passify) the VM becomes another server of that Passify instead:
  nothing is built here, the VM runs that Passify's own install.sh, which
  downloads passifyd from it (same version) as passify-agent.service and
  joins its WireGuard mesh.

.EXAMPLE
  .\scripts\new-vm.ps1
  .\scripts\new-vm.ps1 -Name passify-dev -Cpus 4 -MemoryGB 8 -DiskGB 60
  .\scripts\new-vm.ps1 -Name passify-node2 -Cpus 1 -MemoryGB 2 -DiskGB 20 `
    -AgentServer https://passify.example.com -AgentToken pfs_...
#>
param(
  [string]$Name = "passify-dev",
  [int]$Cpus = 4,
  [int]$MemoryGB = 8,
  [int]$DiskGB = 60,
  [string]$Binary = "",
  [string]$SshKey = "$HOME\.ssh\id_ed25519.pub",
  [string]$AgentServer = "",
  [string]$AgentToken = ""
)
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$vmDir = Join-Path $root "data\vm"
New-Item -ItemType Directory -Force $vmDir | Out-Null

if (-not (Get-Command multipass -ErrorAction SilentlyContinue)) {
  throw "Multipass isn't installed. Install it with: winget install Canonical.Multipass"
}
$agent = [bool]$AgentServer
if ($agent -and -not $AgentToken) { throw "-AgentServer needs -AgentToken (the pfs_... token Add server shows)" }
if ($AgentToken -and -not $agent) { throw "-AgentToken needs -AgentServer (the main Passify's address)" }
$AgentServer = $AgentServer.TrimEnd("/")

function Start-Vm {
  $exists = (multipass list --format csv) -match "^$Name,"
  if ($exists) { return }
  $keys = ""
  if (Test-Path $SshKey) { $keys = "ssh_authorized_keys:`n  - " + (Get-Content $SshKey -Raw).Trim() }
  $cloudInit = Join-Path $vmDir "$Name.cloud-init.yaml"
  @"
#cloud-config
hostname: $Name
package_update: true
packages: [curl, ca-certificates, jq]
$keys
"@ | Set-Content -Encoding ascii $cloudInit
  Write-Host "> Launching Ubuntu 24.04 VM '$Name' ($Cpus CPU, $MemoryGB GB RAM, $DiskGB GB disk)"
  multipass launch 24.04 --name $Name --cpus $Cpus --memory "${MemoryGB}G" --disk "${DiskGB}G" --cloud-init $cloudInit --timeout 1200
  if ($LASTEXITCODE -ne 0) { throw "multipass launch failed" }
}

if ($agent) {
  Start-Vm
  Write-Host "> Installing the Passify agent from $AgentServer"
  # The token goes in as an argument, never into a file on this computer.
  multipass exec $Name -- bash -c "curl -fsSL '$AgentServer/install.sh' | sudo bash -s -- --agent '$AgentServer' '$AgentToken'"
  if ($LASTEXITCODE -ne 0) { throw "agent install failed" }
  $ip = (multipass info $Name --format json | ConvertFrom-Json).info.$Name.ipv4[0]
  Write-Host ""
  Write-Host "Agent VM ready at $ip. It shows up under Servers on $AgentServer."
  Write-Host "  Logs:   multipass exec $Name -- journalctl -u passify-agent -f"
  Write-Host "  Shell:  multipass shell $Name"
  return
}

if (-not $Binary) {
  # Same build as scripts/release.sh, without needing bash on Windows.
  Write-Host "> Building passifyd for Linux"
  # Through cmd: Vite's warnings on stderr would otherwise stop this script.
  Push-Location (Join-Path $root "web"); cmd /c "npm run build --silent 2>&1" | Out-Null; $ok = $LASTEXITCODE -eq 0; Pop-Location
  if (-not $ok) { throw "panel build failed" }
  $Binary = Join-Path $root "dist\passifyd-linux-amd64"
  $ver = "dev-" + (Get-Date -Format "yyyyMMdd.HHmm")
  $saved = @($env:GOOS, $env:GOARCH, $env:CGO_ENABLED)
  $env:GOOS = "linux"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
  Push-Location $root
  go build -trimpath -tags embedpanel -ldflags "-s -w -X main.version=$ver" -o $Binary ./cmd/passifyd
  $ok = $LASTEXITCODE -eq 0
  Pop-Location
  $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $saved
  if (-not $ok) { throw "go build failed" }
}

# The API token: generated here so this computer can use it right away.
$tokenFile = Join-Path $vmDir "$Name.token"
if (-not (Test-Path $tokenFile)) {
  $bytes = New-Object byte[] 24
  [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  $tok = "pfy_" + ([Convert]::ToBase64String($bytes).TrimEnd("=").Replace("+", "-").Replace("/", "_"))
  [IO.File]::WriteAllText($tokenFile, $tok)
}

Start-Vm

Write-Host "> Copying Passify into the VM"
multipass transfer $Binary "${Name}:/tmp/passifyd"
multipass transfer (Join-Path $root "scripts\install.sh") "${Name}:/tmp/install.sh"
multipass transfer $tokenFile "${Name}:/tmp/api-token"
multipass exec $Name -- sudo sh -c "install -d -m 0755 /opt/passify/data && [ -f /opt/passify/data/api-token ] || install -m 0600 /tmp/api-token /opt/passify/data/api-token; rm -f /tmp/api-token"
# The VM sits on a private host-only network, so the panel may listen on it
# directly; on a real server install.sh keeps it on 127.0.0.1.
multipass exec $Name -- sudo PASSIFY_LISTEN=0.0.0.0:7171 bash /tmp/install.sh /tmp/passifyd
if ($LASTEXITCODE -ne 0) { throw "install.sh failed" }

$ip = (multipass info $Name --format json | ConvertFrom-Json).info.$Name.ipv4[0]
Write-Host ""
Write-Host "VM ready."
Write-Host "  Panel:  http://${ip}:7171   (also http://$Name.mshome.net:7171)"
Write-Host "  Token:  $tokenFile"
Write-Host "  Shell:  multipass shell $Name"
