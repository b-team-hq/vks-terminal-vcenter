# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0
#
# install-vks-terminal.ps1: install VKS Terminal for vCenter on a Supervisor and register its vSphere
# Client plugin, as a vCenter administrator; or show it, register the plugin again, or remove it.
# It is install-vks-terminal for Windows: the same questions, checks and options, in PowerShell. It
# asks before it changes anything, and for whatever it is not given.
#
#   irm https://github.com/b-team-hq/vks-terminal-vcenter/releases/latest/download/install-vks-terminal.ps1 | iex
#   & ([scriptblock]::Create((irm <that URL>))) -Status       # with options
#   .\install-vks-terminal.ps1 -Help                          # a copy on disk
#
# Needs Windows PowerShell 5.1 or PowerShell 7, in FullLanguage mode. It talks to vCenter, to the
# Supervisor, to the server it installs, and to GitHub only to download this release's
# supervisor-service.yaml. The password is read without echo, or from VSPHERE_PASSWORD, and stays in
# memory: never a file, never a command line. Every TLS connection is verified: vCenter by this
# machine's CAs, -Ca, or vCenter's own root CA once you have checked its fingerprint; the Supervisor
# by vCenter's trusted roots; the server by the certificate it published.
#
# Everything runs in the script block below, in its own scope: a cut-short download does not parse,
# so nothing runs, and piped to iex it leaves no variables or functions in your session.
try {
& {
[CmdletBinding(PositionalBinding = $false)]
param(
  [switch]$Install, [switch]$Register, [switch]$Status, [switch]$Remove, [switch]$KeepService,
  [string]$VCenter, [string]$User, [string]$Supervisor, [string]$Ca, [string]$Files, [string]$Registry,
  [string]$VCenterAddress, [string]$Privilege, [string]$ToolboxImage, [string]$IdleSignOut, [switch]$ResetSettings, [switch]$Yes, [switch]$Help
)
Set-StrictMode -Version 1
$ErrorActionPreference = 'Stop'
# The release sets this to its version (release.yml); a copy from the repository reads VERSION.
$ReleaseVersion = ''
$VersionFile = 'VERSION'
$Me = 'install-vks-terminal'
$Product = 'VKS Terminal for vCenter'
$Releases = 'https://github.com/b-team-hq/vks-terminal-vcenter/releases'
$ServiceId = 'vks-terminal-vcenter.b-team-hq.github.io'
$ExtensionKey = 'com.github.b-team-hq.vks-terminal-vcenter'
$NamespacePrefix = 'svc-vks-terminal-vcenter-'

function Show-Usage {
  @'
usage: install-vks-terminal.ps1 [options] [-Install]
       install-vks-terminal.ps1 [options] -Register | -Status | -Remove [-KeepService]

  -Install                add the Supervisor Service to vCenter, install or upgrade it on the
                          Supervisor, and register the vSphere Client plugin (the default)
  -Register               register the plugin again, e.g. after the service's address changed
  -Status                 show everything it has: the service on each Supervisor and in vCenter,
                          the plugin, and every object in the service's vSphere Namespace
  -Remove                 unregister the plugin, delete the toolbox pods, uninstall the service and
                          delete what else of it is in its vSphere Namespace; then delete the
                          service from vCenter. It checks it all again, and fails if anything is left
  -KeepService            with -Remove: keep the service and its versions in vCenter

  -VCenter HOST           vCenter, as its certificate names it, e.g. vcenter.example.com (default:
                          asked)
  -User USER              vSphere user (default: VSPHERE_USER, or asked); the password is
                          VSPHERE_PASSWORD, or asked
  -Supervisor NAME        the Supervisor, if vCenter has more than one (default: the one that has
                          the service, or asked). It runs on one Supervisor per vCenter
  -Ca FILE                the PEM CA that signs vCenter's certificate (default: this machine's CAs,
                          or vCenter's own root CA once you have checked its fingerprint)
  -Files DIR              supervisor-service.yaml from DIR (default: this release's, checked
                          against its SHA256SUMS)
  -Registry REGISTRY      a private registry with a copy of this release (see docs/air-gap.md),
                          such as registry.example.com: the server's and the toolbox's images come
                          from REGISTRY/<path> instead of ghcr.io/<owner>/<path>, same digests
  -VCenterAddress ADDR    an address for the server to reach vCenter at, if the Supervisor cannot
                          resolve vCenter's name
  -Privilege PRIVILEGE    the vCenter privilege users need (default Namespaces.Manage)
  -ToolboxImage IMAGE     the users' toolbox image, by digest (default: the service's)
  -IdleSignOut MINUTES    sign out a user who has not opened a terminal or typed in one for this
                          long, removing their tokens from their toolbox pod; 0 never (default 60)
  -ResetSettings          on an upgrade, use only this run's options and the new version's defaults
                          (without it, -VCenterAddress, -Privilege, -IdleSignOut and a -ToolboxImage
                          from another repository, given at the last install or upgrade, are kept
                          unless given again)
  -Yes                    answer yes to every question, except whether to trust a CA

Downloaded with irm, it takes options this way:
  & ([scriptblock]::Create((irm <URL>))) -Status
'@
}

# --- Common to VKS Terminal's PowerShell installers -----------------------------------------------
# Before it: $ReleaseVersion, $VersionFile (relative to the script), $Me, $Product, $Releases and
# the switch $Yes. Errors are thrown as "$Me: ..."; the caller prints them.
function Stop-Install([string]$Message) { throw "${Me}: $Message" }
function Write-Step([string]$Message) { Write-Host "==> $Message" }
function Write-Note([string]$Message) { Write-Host "    $Message" }
$SemVer = '^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.-]+)?$'
$version = $ReleaseVersion
# {}.File: this script's file, or nothing when it came through irm
$scriptFile = {}.File
if (-not $version -and $scriptFile) {
  $f = Join-Path (Split-Path -Parent $scriptFile) $VersionFile
  if (Test-Path -LiteralPath $f) { $version = ([IO.File]::ReadAllText($f)).Trim() }
}
if ($version -and $version -notmatch $SemVer) { Stop-Install "unexpected version $version" }
if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
  Stop-Install "needs PowerShell's FullLanguage mode; this session is in $($ExecutionContext.SessionState.LanguageMode)"
}
# Test-Terminal: whether questions can be asked (a console, not -NonInteractive or redirected input)
function Test-Terminal {
  try {
    if ([Console]::IsInputRedirected -or -not [Environment]::UserInteractive) { return $false }
    foreach ($a in [Environment]::GetCommandLineArgs()) { if ($a -match '^[-/]noni') { return $false } }
    return $true
  } catch { return $false }
}
# Read-Answer PROMPT INSTEAD [-Secret]: an answer typed on the console. INSTEAD says what a run
# without a console needs instead.
function Read-Answer([string]$Prompt, [string]$Instead, [switch]$Secret) {
  if (-not (Test-Terminal)) { Stop-Install "$Instead, or run this in a console" }
  if (-not $Secret) { return (Read-Host -Prompt $Prompt) }
  $s = Read-Host -Prompt $Prompt -AsSecureString
  $b = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($s)
  try { return [Runtime.InteropServices.Marshal]::PtrToStringBSTR($b) }
  finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($b) }
}
# Confirm-Answer QUESTION: whether the answer typed on the console is yes
function Confirm-Answer([string]$Question) {
  if (-not (Test-Terminal)) { Stop-Install "$Question Answer in a console." }
  return ((Read-Host -Prompt "$Question [y/N]") -match '^(y|yes)$')
}
# Confirm-Change QUESTION: Confirm-Answer, unless -Yes
function Confirm-Change([string]$Question) {
  if ($Yes) { return $true }
  if (-not (Test-Terminal)) { Stop-Install "$Question Answer in a console, or pass -Yes." }
  return (Confirm-Answer $Question)
}
# HTTPS with a certificate check of the caller's choice, for every request. A Trust's Mode is
# "system" (this machine's CAs), "roots" (Roots only, and the host's name), "pin" (only the
# certificate whose SHA-256 is Pin) or "any" (none: only to read a certificate, or a CA list that is
# checked before anything trusts it). Connections are not reused, so no request rides on another's
# check. Redirects are followed only when asked, and only to https. The type stays in the session:
# give it a new name with any change to this code.
if (-not ('VksInstall1.Http' -as [type])) {
  Add-Type -IgnoreWarnings -TypeDefinition @'
#pragma warning disable
using System;
using System.Collections.Generic;
using System.IO;
using System.Net;
using System.Net.Security;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;
using System.Text;

namespace VksInstall1 {
  public class Trust {
    public string Mode;
    public X509Certificate2Collection Roots;
    public string Pin;
  }

  public class Reply {
    public int Status;
    public string Error;
    public byte[] Body;
    public WebHeaderCollection Headers;
    public X509Certificate2 Leaf;
    public X509Certificate2Collection Sent;
    public string Text { get { return Body == null ? "" : Encoding.UTF8.GetString(Body); } }
    public string Header(string name) { return Headers == null ? null : Headers[name]; }
  }

  public static class Http {
    static Http() {
      // Windows PowerShell may still offer TLS 1.0 only; where the system chooses, leave it.
      try {
        if (ServicePointManager.SecurityProtocol != 0)
          ServicePointManager.SecurityProtocol = ServicePointManager.SecurityProtocol | SecurityProtocolType.Tls12;
      } catch (Exception) { }
    }

    public static bool Same(byte[] a, byte[] b) {
      if (a == null || b == null || a.Length != b.Length) return false;
      for (int i = 0; i < a.Length; i++) if (a[i] != b[i]) return false;
      return true;
    }

    public static string Sha256(byte[] data, string separator) {
      using (SHA256 h = SHA256.Create()) {
        byte[] d = h.ComputeHash(data);
        StringBuilder s = new StringBuilder();
        for (int i = 0; i < d.Length; i++) { if (i > 0) s.Append(separator); s.Append(d[i].ToString("X2")); }
        return s.ToString();
      }
    }

    // Signer: the certificate in Roots that, alone, signs Leaf through Helpers (which confer no
    // trust), or null
    public static X509Certificate2 Signer(X509Certificate2Collection roots, X509Certificate2 leaf, X509Certificate2Collection helpers) {
      if (roots == null || leaf == null) return null;
      foreach (X509Certificate2 root in roots) {
        X509Chain c = new X509Chain();
        c.ChainPolicy.RevocationMode = X509RevocationMode.NoCheck;
        c.ChainPolicy.VerificationFlags = X509VerificationFlags.AllowUnknownCertificateAuthority;
        c.ChainPolicy.ExtraStore.Add(root);
        if (helpers != null) c.ChainPolicy.ExtraStore.AddRange(helpers);
        c.Build(leaf);
        int n = c.ChainElements.Count;
        if (n == 0 || !Same(c.ChainElements[n - 1].Certificate.RawData, root.RawData)) continue;
        bool ok = true;
        foreach (X509ChainStatus s in c.ChainStatus)
          if (s.Status != X509ChainStatusFlags.NoError && s.Status != X509ChainStatusFlags.UntrustedRoot) ok = false;
        if (ok) return root;
      }
      return null;
    }

    // Messages: an exception's message and its causes', each unless an earlier one says it already
    static string Messages(Exception x) {
      List<string> m = new List<string>();
      for (Exception e = x; e != null; e = e.InnerException) {
        bool said = false;
        foreach (string s in m) if (s.Contains(e.Message)) said = true;
        if (!said) m.Add(e.Message);
      }
      return string.Join(" ", m.ToArray());
    }

    static bool Check(Trust t, X509Certificate cert, X509Chain chain, SslPolicyErrors errors, Reply r) {
      if (cert == null) return false;
      X509Certificate2 leaf = new X509Certificate2(cert);
      X509Certificate2Collection sent = new X509Certificate2Collection();
      if (chain != null) {
        foreach (X509ChainElement e in chain.ChainElements) if (!Same(e.Certificate.RawData, leaf.RawData)) sent.Add(e.Certificate);
        foreach (X509Certificate2 x in chain.ChainPolicy.ExtraStore) if (!Same(x.RawData, leaf.RawData)) sent.Add(x);
      }
      r.Leaf = leaf;
      r.Sent = sent;
      switch (t.Mode) {
        case "any": return true;
        case "system": return errors == SslPolicyErrors.None;
        case "pin": return t.Pin != null && Sha256(leaf.RawData, "") == t.Pin;
        case "roots":
          if ((errors & (SslPolicyErrors.RemoteCertificateNameMismatch | SslPolicyErrors.RemoteCertificateNotAvailable)) != 0) return false;
          return Signer(t.Roots, leaf, sent) != null;
      }
      return false;
    }

    public static Reply Send(string method, string url, Trust trust, IDictionary<string, string> headers,
                             byte[] body, string contentType, int timeoutSeconds, long maxBytes, bool follow) {
      Reply r = new Reply();
      for (int hop = 0; ; hop++) {
        if (!url.StartsWith("https://", StringComparison.OrdinalIgnoreCase)) { r.Error = "not an https address: " + url; return r; }
        try {
          HttpWebRequest q = (HttpWebRequest)WebRequest.Create(url);
          q.Method = method;
          q.KeepAlive = false;
          q.AllowAutoRedirect = false;
          q.Timeout = timeoutSeconds * 1000;
          q.ReadWriteTimeout = timeoutSeconds * 1000;
          q.UserAgent = "vks-terminal-installer";
          Trust t = trust;
          Reply seen = r;
          q.ServerCertificateValidationCallback = delegate (object s, X509Certificate c, X509Chain ch, SslPolicyErrors e) {
            return Check(t, c, ch, e, seen);
          };
          if (headers != null)
            foreach (KeyValuePair<string, string> h in headers) {
              if (string.Equals(h.Key, "Accept", StringComparison.OrdinalIgnoreCase)) q.Accept = h.Value;
              else q.Headers[h.Key] = h.Value;
            }
          if (body != null) {
            q.ContentType = contentType;
            q.ContentLength = body.Length;
            using (Stream s = q.GetRequestStream()) s.Write(body, 0, body.Length);
          } else if (method != "GET" && method != "DELETE" && method != "HEAD") {
            q.ContentLength = 0;
          }
          HttpWebResponse p;
          try { p = (HttpWebResponse)q.GetResponse(); }
          catch (WebException w) {
            p = w.Response as HttpWebResponse;
            if (p == null) { r.Status = 0; r.Error = Messages(w); return r; }
          }
          using (p) {
            r.Status = (int)p.StatusCode;
            r.Headers = p.Headers;
            using (Stream s = p.GetResponseStream())
            using (MemoryStream m = new MemoryStream()) {
              byte[] buf = new byte[65536];
              int n;
              while ((n = s.Read(buf, 0, buf.Length)) > 0) {
                m.Write(buf, 0, n);
                if (maxBytes > 0 && m.Length > maxBytes) { r.Status = 0; r.Error = "the reply is larger than " + maxBytes + " bytes"; return r; }
              }
              r.Body = m.ToArray();
            }
            string location = p.Headers["Location"];
            if (follow && r.Status >= 300 && r.Status < 400 && location != null) {
              if (hop >= 5) { r.Status = 0; r.Error = "too many redirects"; return r; }
              url = new Uri(new Uri(url), location).AbsoluteUri;
              method = "GET";
              body = null;
              continue;
            }
          }
          return r;
        } catch (Exception x) {
          r.Status = 0;
          r.Error = Messages(x);
          return r;
        }
      }
    }
  }
}
'@
}
# New-Trust MODE [ROOTS] [PIN]: a certificate check for Invoke-Https (see above)
function New-Trust([string]$Mode, $Roots = $null, [string]$Pin = '') {
  $t = New-Object VksInstall1.Trust
  $t.Mode = $Mode
  if ($Roots) {
    $c = New-Object Security.Cryptography.X509Certificates.X509Certificate2Collection
    foreach ($r in $Roots) { [void]$c.Add($r) }
    $t.Roots = $c
  }
  $t.Pin = $Pin
  return $t
}
# Invoke-Https METHOD URL TRUST [HEADERS] [BODY] [CONTENT-TYPE]: the reply. Its Status is the HTTP
# status, or 0 with an Error for none; Text is its body.
function Invoke-Https([string]$Method, [string]$Url, $Trust, [hashtable]$Headers = @{}, $Body = $null,
                      [string]$ContentType = 'application/json', [int]$Timeout = 120, [long]$MaxBytes = 0, [switch]$Follow) {
  $h = New-Object 'System.Collections.Generic.Dictionary[string,string]'
  foreach ($k in $Headers.Keys) { $h[$k] = [string]$Headers[$k] }
  if ($Body -is [string]) { $Body = [Text.Encoding]::UTF8.GetBytes($Body) }
  return [VksInstall1.Http]::Send($Method, $Url, $Trust, $h, [byte[]]$Body, $ContentType, $Timeout, $MaxBytes, [bool]$Follow)
}
function Test-Ok($Reply) { return ($Reply.Status -ge 200 -and $Reply.Status -lt 300) }
# Get-ReplyError REPLY: why a call did not succeed, in one line
function Get-ReplyError($Reply) {
  if ($Reply.Status -eq 0) { return $Reply.Error }
  $why = $Reply.Text
  try { $j = ConvertFrom-Json $Reply.Text } catch { $j = $null }
  if ($j) {
    foreach ($w in @($(if ($j.messages) { @($j.messages)[0].default_message }), $j.message, $j.error_description, $j.error_type, $j.error)) {
      if ($w -is [string] -and $w) { $why = $w; break }
    }
  }
  $why = $why -replace '\p{Cc}+', ' '
  if ($why.Length -gt 300) { $why = $why.Substring(0, 300) }
  return "HTTP $($Reply.Status) $why"
}
# Get-ReleaseFile FILE: FILE's bytes from this version's GitHub release, checked against its SHA256SUMS
function Get-ReleaseFile([string]$File) {
  Write-Step "Downloading $File from $Product $version's GitHub release"
  $got = @{}
  foreach ($f in @($File, 'SHA256SUMS')) {
    $r = Invoke-Https GET "$Releases/download/v$version/$f" (New-Trust system) -Timeout 300 -MaxBytes 200MB -Follow
    if ($r.Status -ne 200) { Stop-Install "could not download $f from $Product $version's GitHub release ($(Get-ReplyError $r))" }
    $got[$f] = $r.Body
  }
  $want = ''
  foreach ($line in ([Text.Encoding]::UTF8.GetString($got['SHA256SUMS']) -split "`n")) {
    $p = @($line.Trim() -split '\s+')
    if ($p.Count -eq 2 -and ($p[1] -eq $File -or $p[1] -eq "*$File")) { $want = $p[0].ToUpperInvariant() }
  }
  if (-not $want -or $want -ne [VksInstall1.Http]::Sha256($got[$File], '')) { Stop-Install "$File does not match the release's SHA256SUMS" }
  return , $got[$File]
}
# ConvertFrom-Pem TEXT: the certificates in PEM TEXT
function ConvertFrom-Pem([string]$Text) {
  $certs = @()
  foreach ($m in [regex]::Matches($Text, '-----BEGIN CERTIFICATE-----([A-Za-z0-9+/=\s]+?)-----END CERTIFICATE-----')) {
    $der = [Convert]::FromBase64String(($m.Groups[1].Value -replace '\s', ''))
    $certs += New-Object Security.Cryptography.X509Certificates.X509Certificate2 (, $der)
  }
  return , $certs
}
# ConvertTo-Pem CERT: CERT as PEM text
function ConvertTo-Pem($Cert) {
  $b = [Convert]::ToBase64String($Cert.RawData)
  $lines = for ($i = 0; $i -lt $b.Length; $i += 64) { $b.Substring($i, [Math]::Min(64, $b.Length - $i)) }
  return "-----BEGIN CERTIFICATE-----`n$($lines -join "`n")`n-----END CERTIFICATE-----`n"
}
function Get-Fingerprint($Cert) { return [VksInstall1.Http]::Sha256($Cert.RawData, ':') }
# Read-CaFile FILE: the certificates in the PEM file FILE
function Read-CaFile([string]$File) {
  if (-not (Test-Path -LiteralPath $File -PathType Leaf)) { Stop-Install "-Ca ${File}: no such file" }
  $certs = ConvertFrom-Pem ([IO.File]::ReadAllText((Convert-Path -LiteralPath $File)))
  if ($certs.Count -eq 0) { Stop-Install "-Ca $File is not a PEM certificate file" }
  return , $certs
}
# Get-Certificates URL: the reply to an unverified request to URL, for its certificate (Leaf) and
# those the server sent with it (Sent)
function Get-Certificates([string]$Url) {
  $r = Invoke-Https GET $Url (New-Trust any) -Timeout 30
  if (-not $r.Leaf) { Stop-Install "could not connect to $Url, or read its certificate ($($r.Error))" }
  return $r
}
# Confirm-Trust CERT WHAT HOST QUESTION: whether to trust CERT, asked with its name and SHA-256
# fingerprint. What is shown is what is trusted.
function Confirm-Trust($Cert, [string]$What, [string]$HostName, [string]$Question) {
  $fp = Get-Fingerprint $Cert
  if (-not (Test-Terminal)) {
    Stop-Install "$What's root CA is $($Cert.Subject), SHA-256 fingerprint $fp. Once you have checked that, pass the CA with -Ca FILE, or answer in a console."
  }
  Write-Host "$What's certificate is signed by this root CA:"
  Write-Host "  $($Cert.Subject)"
  Write-Host "  SHA-256 fingerprint $fp"
  Write-Host "Check the fingerprint against the CA your browser shows for $HostName, or ask whoever runs your CA."
  if (-not (Confirm-Answer $Question)) { Stop-Install 'CA not trusted: pass it with -Ca FILE' }
}
# Test-TokenOk TOKEN: whether a token from a reply is safe to put in a header
function Test-TokenOk([string]$Token) { return ($Token -match '^[A-Za-z0-9._~+/=-]+$') }
# Wait-Until TRIES SECONDS SCRIPT: run SCRIPT until it returns true, at most TRIES times
function Wait-Until([int]$Tries, [int]$Seconds, [scriptblock]$Script) {
  for ($i = 1; $i -le $Tries; $i++) {
    if (& $Script) { return $true }
    if ($i -lt $Tries) { Start-Sleep -Seconds $Seconds }
  }
  return $false
}
# --- End of the common part -----------------------------------------------------------------------

# --- Options --------------------------------------------------------------------------------------
if ($Help) { Show-Usage; return }
$modes = @()
if ($Install) { $modes += 'install' }
if ($Register) { $modes += 'register' }
if ($Status) { $modes += 'status' }
if ($Remove) { $modes += 'remove' }
if ($modes.Count -gt 1) { Stop-Install 'one of -Install, -Register, -Status, -Remove' }
$mode = 'install'
if ($modes.Count -eq 1) { $mode = $modes[0] }
else { Write-Step "Installing $Product (-Status, -Register and -Remove do the rest; -Help lists every option)" }
if ($KeepService -and $mode -ne 'remove') { Stop-Install '-KeepService goes with -Remove' }
if ($ResetSettings -and $mode -ne 'install') { Stop-Install '-ResetSettings goes with -Install' }
if ($IdleSignOut -and -not ($IdleSignOut -match '^[0-9]{1,3}$' -and [int]$IdleSignOut -le 600)) { Stop-Install '-IdleSignOut takes minutes, 0 to 600' }
if ($ToolboxImage -and $ToolboxImage -cnotmatch '@sha256:[0-9a-f]{64}$') {
  Stop-Install ("-ToolboxImage $ToolboxImage has no digest. Users' tokens go into pods of this image, so whoever " +
    'can move its tag could change them: pin it as IMAGE@sha256:DIGEST.')
}
$registryHost = $Registry -replace '/$', ''
if ($registryHost -and $registryHost -cnotmatch '^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*$') {
  Stop-Install '-Registry must look like registry.example.com[:port][/path], in lower case'
}
$vc = $VCenter
if (-not $vc) { $vc = Read-Answer "vCenter's address (e.g. vcenter.example.com)" 'pass -VCenter HOST' }
$vc = (($vc -replace '\s', '') -replace '^https://', '') -replace '/$', ''
if ($vc -notmatch '^[A-Za-z0-9.-]+(:[0-9]+)?$') { Stop-Install "vCenter's address must be a host name, e.g. vcenter.example.com" }
$vcHost = ($vc -split ':')[0]
$vcCa = $null
if ($Ca) { $vcCa = Read-CaFile $Ca }
$userName = $User
if (-not $userName) { $userName = $env:VSPHERE_USER }
if (-not $userName) { $userName = Read-Answer 'vSphere user (e.g. administrator@vsphere.local)' 'pass -User USER' }
if ($userName -notmatch '^[^:\s\p{Cc}]+$') { Stop-Install 'unexpected characters in the user name' }

# What a run holds: vCenter's and the Supervisor's sessions, and what it learns about them
$run = @{ password = ''; session = ''; vimSession = ''; vim = ''; svToken = ''
  # The settings the service gets: these options, and on an upgrade what Set-KeptSettings keeps.
  address = [string]$VCenterAddress; privilege = [string]$Privilege; toolboxImage = [string]$ToolboxImage; idle = [string]$IdleSignOut
}

# --- The file to install: from -Files DIR, or this release's --------------------------------------
$package = $null
if ($mode -eq 'install') {
  if ($Files) {
    $f = Join-Path $Files 'supervisor-service.yaml'
    if (-not (Test-Path -LiteralPath $f -PathType Leaf)) { Stop-Install "cannot read $f" }
    $package = [IO.File]::ReadAllBytes((Convert-Path -LiteralPath $f))
  } else {
    if (-not $version) { Stop-Install 'which release? Use the install-vks-terminal.ps1 of a GitHub release, or pass -Files DIR' }
    $package = Get-ReleaseFile 'supervisor-service.yaml'
  }
  # With -Registry, the images' addresses on the private registry: the same path, without ghcr.io
  # and its owner, and the same digest.
  if ($registryHost) {
    $text = [Text.Encoding]::UTF8.GetString($package) -creplace 'ghcr[.]io/[a-z0-9]([-a-z0-9]*[a-z0-9])?/', "$registryHost/"
    if ($text -cnotmatch ([regex]::Escape("$registryHost/") + '[^\s"]*@sha256:')) { Stop-Install "supervisor-service.yaml names no image to pull from $registryHost" }
    $package = (New-Object Text.UTF8Encoding $false).GetBytes($text)
    Write-Step "Images from $registryHost"
  }
}
# Get-PackageVersion: spec.version of the document whose kind is Package, in the Supervisor Service
# file (block-style YAML, as a release writes it)
function Get-PackageVersion([string]$Text) {
  $kind = ''; $ver = ''; $spec = $false
  foreach ($l in @($Text -split "`r?`n") + '---') {
    if ($l -match '^---') {
      if ($kind -eq 'Package' -and $ver) { return $ver.Trim('"', "'") }
      $kind = ''; $ver = ''; $spec = $false
      continue
    }
    if ($l -match '^[^ #]') { $spec = ($l -match '^spec:') }
    if ($l -match '^kind:\s*(\S+)') { $kind = $Matches[1] }
    if ($spec -and $l -match '^  version:\s*(\S+)') { $ver = $Matches[1] }
  }
  return ''
}
$serviceVersion = ''
if ($mode -eq 'install') {
  $serviceVersion = Get-PackageVersion ([Text.Encoding]::UTF8.GetString($package))
  if ($serviceVersion -notmatch $SemVer) { Stop-Install "supervisor-service.yaml is not a Supervisor Service file of $Product" }
}

# --- Trust: -Ca, this machine's CAs, or the root CA in vCenter's own CA list ----------------------
# Get-VCenterRoots: the CA certificates in vCenter's CA list (certs/download.zip, which needs no
# login), unverified: the question that follows is the check
function Get-VCenterRoots {
  $r = Invoke-Https GET "https://$vc/certs/download.zip" (New-Trust any) -Timeout 60 -MaxBytes 1000000
  if ($r.Status -ne 200) { Stop-Install "could not download vCenter's CA list (https://$vc/certs/download.zip): $(Get-ReplyError $r)" }
  Add-Type -AssemblyName System.IO.Compression
  $certs = @()
  $zip = New-Object IO.Compression.ZipArchive (New-Object IO.MemoryStream (, $r.Body))
  try {
    foreach ($e in $zip.Entries) {
      if ($e.FullName -notmatch '^certs/lin/[^/]+\.0$') { continue }
      $reader = New-Object IO.StreamReader ($e.Open())
      try { $certs += ConvertFrom-Pem $reader.ReadToEnd() } finally { $reader.Dispose() }
    }
  } finally { $zip.Dispose() }
  if ($certs.Count -eq 0) { Stop-Install "vCenter's CA list has no CA certificates" }
  return , $certs
}
if ($vcCa) {
  $vcTrust = New-Trust roots $vcCa
} else {
  $vcTrust = New-Trust system
  $r = Invoke-Https GET "https://$vc/" $vcTrust -Timeout 30
  if ($r.Status -eq 0) {
    $seen = Get-Certificates "https://$vc/"
    $root = [VksInstall1.Http]::Signer((New-Trust roots (Get-VCenterRoots)).Roots, $seen.Leaf, $seen.Sent)
    if (-not $root) { Stop-Install "this machine does not trust vCenter's certificate, and no CA in vCenter's CA list signs it: pass the CA with -Ca FILE" }
    Confirm-Trust $root vCenter $vcHost 'Trust this CA for vCenter?'
    $vcTrust = New-Trust roots @($root)
  }
}
$r = Invoke-Https GET "https://$vc/" $vcTrust -Timeout 30
if ($r.Status -eq 0) { Stop-Install "vCenter's certificate does not verify$(if ($Ca) { " with the CA in $Ca" }) ($($r.Error))" }

# --- vCenter --------------------------------------------------------------------------------------
function ConvertTo-JsonText($Value) { return (ConvertTo-Json -InputObject $Value -Depth 20 -Compress) }
function Get-BasicAuth { return 'Basic ' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes("${userName}:$($run.password)")) }
# Invoke-Api METHOD PATH [BODY]: vCenter's REST API, in the session
function Invoke-Api([string]$Method, [string]$Path, $Body = $null) {
  $r = Invoke-Https $Method "https://$vc/api$Path" $vcTrust @{ 'vmware-api-session-id' = $run.session; Accept = 'application/json' } $Body
  if ($r.Status -eq 0) { Stop-Install "could not reach vCenter at ${vc}: $($r.Error)" }
  return $r
}
# Test-Exists PATH: whether vCenter has PATH: true on 2xx, false on 404. A 429 or 5xx is tried again
# for two minutes; that or any other answer then ends the run: an error is not proof that something
# is gone, and what follows (deleting pods, keys and the service) must not run on a guess. The answer
# for true is in $run.found.
function Test-Exists([string]$Path) {
  for ($i = 1; $i -le 12; $i++) {
    $r = Invoke-Api GET $Path
    if (Test-Ok $r) { $run.found = $r; return $true }
    if ($r.Status -eq 404) { return $false }
    if ($r.Status -ne 429 -and ($r.Status -lt 500 -or $r.Status -gt 599)) { break }
    if ($i -lt 12) { Start-Sleep -Seconds 10 }
  }
  Stop-Install "could not tell whether $Path is there: vCenter answered $(Get-ReplyError $r)"
}
# Invoke-Vim METHOD [JSON]: ExtensionManager, over VI/JSON; the reply's body
function Invoke-Vim([string]$Method, [string]$Json = '{}') {
  $r = Invoke-Https POST "https://$vc/sdk/vim25/$($run.vim)/ExtensionManager/ExtensionManager/$Method" $vcTrust @{ 'vmware-api-session-id' = $run.vimSession } $Json
  if ($r.Status -eq 0) { Stop-Install "could not reach vCenter at ${vc}: $($r.Error)" }
  if (-not (Test-Ok $r)) { Stop-Install "vCenter ${Method}: $(Get-ReplyError $r)" }
  return $r.Text
}

function Connect-VCenter {
  $run.password = $env:VSPHERE_PASSWORD
  if (-not $run.password) { $run.password = Read-Answer "Password for $userName (hidden)" 'set VSPHERE_PASSWORD' -Secret }
  if (-not $run.password) { Stop-Install 'no password' }
  Write-Step "Signing in to vCenter $vc as $userName"
  # VI/JSON at vCenter's own API release: older releases lack ExtensionServerInfo.serverCertificate.
  $r = Invoke-Https GET "https://$vc/sdk/vimServiceVersions.xml" $vcTrust
  if ($r.Status -ne 200 -or $r.Text -notmatch '<version>([0-9.]+)</version>') { Stop-Install "vCenter at $vc did not give its API release" }
  $run.vim = $Matches[1]
  $r = Invoke-Https POST "https://$vc/api/session" $vcTrust @{ Authorization = (Get-BasicAuth); Accept = 'application/json' }
  if ($r.Status -eq 0) { Stop-Install "could not reach vCenter at ${vc}: $($r.Error)" }
  if (-not (Test-Ok $r)) { Stop-Install "vCenter did not accept the user name or password ($(Get-ReplyError $r))" }
  $s = [string](ConvertFrom-Json $r.Text)
  if (-not (Test-TokenOk $s)) { Stop-Install "no session in vCenter's reply" }
  $run.session = $s
  $r = Invoke-Https POST "https://$vc/sdk/vim25/$($run.vim)/SessionManager/SessionManager/Login" $vcTrust @{} (ConvertTo-JsonText ([ordered]@{ userName = $userName; password = $run.password }))
  $s = $r.Header('vmware-api-session-id')
  if (-not (Test-Ok $r) -or -not (Test-TokenOk $s)) { Stop-Install "vCenter VI/JSON sign-in failed ($(Get-ReplyError $r))" }
  $run.vimSession = $s
}
function Disconnect-VCenter {
  if ($run.vimSession) {
    [void](Invoke-Https POST "https://$vc/sdk/vim25/$($run.vim)/SessionManager/SessionManager/Logout" $vcTrust @{ 'vmware-api-session-id' = $run.vimSession } '{}' -Timeout 30)
  }
  if ($run.session) {
    [void](Invoke-Https DELETE "https://$vc/api/session" $vcTrust @{ 'vmware-api-session-id' = $run.session } -Timeout 30)
  }
  $run.session = ''; $run.vimSession = ''; $run.password = ''
}

# Find-Supervisor: the Supervisor's ID, name and API endpoint, in $run
function Find-Supervisor {
  $r = Invoke-Api GET /vcenter/namespace-management/supervisors/summaries
  if (-not (Test-Ok $r)) { Stop-Install "vCenter lists no Supervisors: $(Get-ReplyError $r)" }
  $all = @()
  foreach ($s in (ConvertFrom-Json $r.Text).items) { $all += [pscustomobject]@{ id = $s.supervisor; name = $s.info.name; endpoint = [string]$s.info.APIEndpoint } }
  $names = ($all | ForEach-Object { $_.name }) -join ', '
  $run.supervisors = $all
  $want = $Supervisor
  # To show or remove the service, the Supervisor that has it, if it is the only one.
  if (-not $want -and $all.Count -gt 1 -and $mode -ne 'install') {
    $run.sup = ''
    $with = @(Get-InstalledElsewhere)
    if ($with.Count -eq 1) { $want = $with[0]; Write-Note "Supervisor $want has the service" }
  }
  if (-not $want -and $all.Count -gt 1) {
    $want = Read-Answer "vCenter has more than one Supervisor. Which one ($names)" 'pass -Supervisor NAME'
  }
  $matching = @($all | Where-Object { -not $want -or $_.id -eq $want -or $_.name -eq $want })
  if ($matching.Count -ne 1) { Stop-Install "vCenter has no Supervisor $(if ($want) { "$want " })(it has: $(if ($names) { $names } else { 'none' }))" }
  $run.sup = $matching[0].id
  $run.supName = $matching[0].name
  $run.endpoint = $matching[0].endpoint
  if (-not $run.endpoint) { Stop-Install "Supervisor $($run.supName) has no API endpoint yet" }
  Write-Note "Supervisor $($run.supName) ($($run.sup)), API endpoint $($run.endpoint)"
}

# Get-TrustedRoots: vCenter's trusted root certificates, in $run. They verify the Supervisor's API
# endpoint, here and in the server.
function Get-TrustedRoots {
  $r = Invoke-Api GET /vcenter/certificate-management/vcenter/trusted-root-chains
  if (-not (Test-Ok $r)) { Stop-Install "vCenter returned no trusted root certificates: $(Get-ReplyError $r)" }
  $pem = @()
  $chains = ConvertFrom-Json $r.Text
  foreach ($c in $chains) {
    $one = Invoke-Api GET "/vcenter/certificate-management/vcenter/trusted-root-chains/$($c.chain)"
    if (Test-Ok $one) { $pem += @((ConvertFrom-Json $one.Text).cert_chain.cert_chain) }
  }
  $run.trustedPem = ($pem -join "`n")
  $certs = ConvertFrom-Pem $run.trustedPem
  if ($certs.Count -eq 0) { Stop-Install 'vCenter returned no trusted root certificates' }
  $run.svTrust = New-Trust roots $certs
}

# --- The Supervisor -------------------------------------------------------------------------------
# Connect-Supervisor: the administrator's Supervisor token, for its Kubernetes API (proxied on the
# endpoint's port 443, which vCenter's roots verify)
function Connect-Supervisor {
  $r = Invoke-Https POST "https://$($run.endpoint)/wcp/login" $run.svTrust @{ Authorization = (Get-BasicAuth); Accept = 'application/json' } -Timeout 60
  if ($r.Status -eq 0) { Stop-Install "could not reach the Supervisor at $($run.endpoint), or vCenter's roots do not verify it ($($r.Error))" }
  $t = ''
  if (Test-Ok $r) { $t = [string](ConvertFrom-Json $r.Text).session_id }
  if (-not (Test-TokenOk $t)) { Stop-Install "the Supervisor did not accept the sign-in of $userName" }
  $run.svToken = $t
}
# Get-Kube PATH: GET from the Supervisor's Kubernetes API, as the administrator: the object, or
# nothing for a 404
function Get-Kube([string]$Path) {
  $r = Invoke-Https GET "https://$($run.endpoint)$Path" $run.svTrust @{ Authorization = "Bearer $($run.svToken)"; Accept = 'application/json' } -Timeout 60
  if ($r.Status -eq 404) { return $null }
  if (-not (Test-Ok $r)) { Stop-Install "the Supervisor: GET ${Path}: $(Get-ReplyError $r)" }
  return (ConvertFrom-Json $r.Text)
}
# Invoke-Kube METHOD PATH: the reply to a call to the Supervisor's Kubernetes API, as the
# administrator
function Invoke-Kube([string]$Method, [string]$Path) {
  return (Invoke-Https $Method "https://$($run.endpoint)$Path" $run.svTrust @{ Authorization = "Bearer $($run.svToken)"; Accept = 'application/json' } -Timeout 60)
}
# Remove-Objects NS OBJECTS [-Once]: deletes the toolbox pods in NS and the objects named (secrets/x,
# deployments.apps/x), and waits until they are gone: five minutes at most, and not at all for what
# the Supervisor refuses. Only a 404 says that an object is gone. Returns what is left, a line for
# each with the reason: nothing once everything is gone. With -Once it does not wait.
function Remove-Objects([string]$Ns, [string[]]$Objects = @(), [switch]$Once) {
  $left = @()
  for ($try = 1; $try -le 60; $try++) {
    $left = @(); $waiting = $false
    $all = @()
    $r = Invoke-Kube GET "/api/v1/namespaces/$Ns/pods?labelSelector=app.kubernetes.io%2Fname%3Dvks-terminal-vcenter-toolbox"
    if (Test-Ok $r) {
      # Never pods/ alone, which is every pod in NS.
      foreach ($p in @((ConvertFrom-Json $r.Text).items)) { if ($p -and $p.metadata.name) { $all += "pods/$($p.metadata.name)" } }
    } elseif ($r.Status -ne 404) {
      $left += "the toolbox pods, which could not be listed: $(Get-ReplyError $r)"
      if (Test-Transient $r) { $waiting = $true }
    }
    foreach ($o in @($all + $Objects | Where-Object { $_ } | Select-Object -Unique)) {
      $r = Invoke-Kube DELETE (Get-ObjectPath $Ns $o)
      if ($r.Status -eq 404) { continue }
      if (Test-Ok $r) { $left += "${o}: still being deleted"; $waiting = $true; continue }
      $left += "${o}: $(Get-ReplyError $r)"
      if (Test-Transient $r) { $waiting = $true }
    }
    if ($Once -or -not $waiting) { break }
    if ($try -lt 60) { Start-Sleep -Seconds 5 }
  }
  return , $left
}
# Get-ObjectPath NS TYPE/NAME: the object's path in the Supervisor's Kubernetes API. TYPE is a core
# type (pods), or a type and its API group (deployments.apps), whose version the last sweep found.
function Get-ObjectPath([string]$Ns, [string]$Object) {
  $type, $name = $Object -split '/', 2
  $base = '/api/v1'
  if ($type.Contains('.')) {
    $base = $run.types[$type]
    if (-not $base) { $base = "/apis/$($type.Substring($type.IndexOf('.') + 1))/unknown" }
  }
  return "$base/namespaces/$Ns/$(($type -split '\.')[0])/$name"
}

# --- What is there: the inventory -Status shows and -Remove checks --------------------------------
# Get-InstalledElsewhere: the names of the Supervisors other than $run.sup that have the service
# installed. VKS Terminal for vCenter runs on one Supervisor per vCenter: its plugin is one per
# vCenter, and points at one server. Fails if vCenter cannot say for one of them: that is not proof
# that it has none.
function Get-InstalledElsewhere {
  $with = @()
  foreach ($s in $run.supervisors) {
    if ($s.id -eq $run.sup) { continue }
    if (Test-Exists "/vcenter/namespace-management/supervisors/$($s.id)/supervisor-services/$ServiceId") { $with += $s.name }
  }
  return $with  # call it as @(Get-InstalledElsewhere)
}
# Assert-OneSupervisor: ends the run, with nothing changed, if another Supervisor has the service.
function Assert-OneSupervisor {
  $others = @(Get-InstalledElsewhere)
  if ($others.Count -gt 0) {
    Stop-Install ("Supervisor $($others -join ', ') has $Product already, and it runs on one Supervisor per vCenter: " +
      'its plugin is one per vCenter, and points at one server. Nothing changed. To move it, run -Remove there first.')
  }
}

# The types of object VKS Terminal for vCenter makes in its vSphere Namespace: its package's, those
# Kubernetes makes for them, and its server's. A sweep that cannot list one of them cannot say that
# nothing of VKS Terminal is left.
$ProductTypes = @('pods', 'secrets', 'configmaps', 'services', 'serviceaccounts', 'endpoints', 'deployments.apps',
  'replicasets.apps', 'endpointslices.discovery.k8s.io', 'roles.rbac.authorization.k8s.io', 'rolebindings.rbac.authorization.k8s.io')

# Get-Label LABELS KEY: a label's value, or nothing
function Get-Label($Labels, [string]$Key) {
  if ($Labels) { $p = $Labels.PSObject.Properties[$Key]; if ($p) { return [string]$p.Value } }
  return ''
}
# Invoke-Sweep NS: every object in NS, of every type the Supervisor's Kubernetes API can list there,
# but events (a record of what happened, which expires on its own): ours (TYPE/NAME, VKS Terminal
# for vCenter's: by its labels, or by its name), theirs (anything else: the Supervisor's own, or
# someone else's) and unchecked (TYPE: why it could not be listed). Keeps each type's API path in
# $run.types, for Get-ObjectPath. Fails, with Why, if the API does not say which types it has.
function Invoke-Sweep([string]$Ns, [string]$Why) {
  $found = [pscustomobject]@{ ours = @(); theirs = @(); unchecked = @() }
  $run.types = @{}
  $r = Invoke-Kube GET /apis
  if (-not (Test-Ok $r)) { Stop-Install "${Why}: the Supervisor's API groups: $(Get-ReplyError $r)" }
  $versions = @('v1') + @((ConvertFrom-Json $r.Text).groups | ForEach-Object { [string]$_.preferredVersion.groupVersion } | Where-Object { $_ })
  foreach ($gv in $versions) {
    if ($gv -eq 'v1') { $base = '/api/v1'; $group = '' } else { $base = "/apis/$gv"; $group = '.' + ($gv -replace '/[^/]*$', '') }
    $r = Invoke-Kube GET $base
    if (-not (Test-Ok $r)) {
      if ($gv -eq 'v1') { Stop-Install "${Why}: the Supervisor's core API: $(Get-ReplyError $r)" }
      $found.unchecked += "every type in $($group.Substring(1)): $(Get-ReplyError $r)"
      continue
    }
    foreach ($res in @((ConvertFrom-Json $r.Text).resources)) {
      if (-not $res -or $res.namespaced -ne $true -or ([string]$res.name).Contains('/') -or @($res.verbs) -notcontains 'list') { continue }
      $type = "$($res.name)$group"
      if ($type -eq 'events' -or $type -eq 'events.events.k8s.io') { continue }
      $run.types[$type] = $base
      $l = Invoke-Kube GET "$base/namespaces/$Ns/$($res.name)"
      if ($l.Status -eq 404) { continue }
      if (-not (Test-Ok $l)) { $found.unchecked += "${type}: $(Get-ReplyError $l)"; continue }
      foreach ($i in @((ConvertFrom-Json $l.Text).items)) {
        $n = [string]$i.metadata.name
        if (-not $n) { continue }
        $labels = $i.metadata.labels
        $ours = (Get-Label $labels 'app.kubernetes.io/part-of') -eq 'vks-terminal-vcenter' -or
          @('vks-terminal-vcenter', 'vks-terminal-vcenter-toolbox') -contains (Get-Label $labels 'app.kubernetes.io/name') -or
          (Get-Label $labels 'kubernetes.io/service-name') -eq 'vks-terminal-vcenter' -or
          $n -eq 'vks-terminal-vcenter' -or $n.StartsWith('vks-terminal-vcenter-') -or $n.StartsWith('vks-terminal-vcenter.')
        if ($ours) { $found.ours += "$type/$n" } else { $found.theirs += "$type/$n" }
      }
    }
  }
  return $found
}
# Get-UncheckedProductTypes UNCHECKED: the lines about types VKS Terminal makes
function Get-UncheckedProductTypes([string[]]$Unchecked) {
  return , @($Unchecked | Where-Object {
      $type = ($_ -split ':', 2)[0]
      $ProductTypes -contains $type -or
      ($type -like 'every type in *' -and @($ProductTypes | Where-Object { $_.EndsWith('.' + $type.Substring(14)) }).Count -gt 0)
    })
}
# Show-Sweep NS FOUND: what Invoke-Sweep found, as notes
function Show-Sweep([string]$Ns, $Found) {
  if ($Found.ours.Count -gt 0) {
    Write-Note "$Product's objects in ${Ns}:"
    foreach ($o in $Found.ours) { Write-Note "  $o" }
  } else {
    Write-Note "No object of $Product in $Ns"
  }
  if ($Found.theirs.Count -gt 0) {
    Write-Note "Other objects in $Ns (the Supervisor's, or someone else's; never deleted here):"
    foreach ($o in $Found.theirs) { Write-Note "  $o" }
  }
  if ($Found.unchecked.Count -gt 0) {
    Write-Note "Types that could not be listed in $Ns, so not checked:"
    foreach ($o in $Found.unchecked) { Write-Note "  $o" }
  }
}
# Test-Transient REPLY: whether the same call may succeed later
function Test-Transient($Reply) { return ($Reply.Status -eq 0 -or $Reply.Status -eq 429 -or ($Reply.Status -ge 500 -and $Reply.Status -le 599)) }
# Get-LoadBalancerAddress SERVICE: the Kubernetes Service's load balancer address, or nothing
function Get-LoadBalancerAddress($Service) {
  if (-not $Service -or -not $Service.status.loadBalancer.ingress) { return '' }
  $in = @($Service.status.loadBalancer.ingress)[0]
  if ($in.ip) { return [string]$in.ip }
  return [string]$in.hostname
}
# Get-ServiceNamespace: the service's vSphere Namespace. vCenter's record of the installed service
# names it, and the Supervisor labels it with the service's ID; with the service no longer
# installed, the one labelled namespace. Nothing if there is none; fails if the two disagree, or
# several are labelled, rather than guess at a namespace that someone else could have named.
function Get-ServiceNamespace {
  $named = ''
  $r = Invoke-Api GET "/vcenter/namespace-management/supervisors/$($run.sup)/supervisor-services/$ServiceId"
  if (Test-Ok $r) {
    $config = [string](ConvertFrom-Json $r.Text).yaml_service_config
    if ($config) {
      $yaml = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($config))
      if ($yaml -match '(?m)^namespace: *"?([a-z0-9-]*)"? *\r?$') { $named = $Matches[1] }
    }
  }
  $list = Get-Kube "/api/v1/namespaces?labelSelector=appplatform.vmware.com%2FserviceId%3D$(($ServiceId -split '\.')[0])"
  $labelled = @()
  if ($list) { foreach ($n in $list.items) { if ([string]$n.metadata.name -like "$NamespacePrefix*") { $labelled += [string]$n.metadata.name } } }
  if ($named) {
    if ($labelled -notcontains $named) { Stop-Install "vCenter says the service runs in $named, but the Supervisor does not label it as the service's" }
    return $named
  }
  if ($labelled.Count -gt 1) { Stop-Install "several vSphere Namespaces are labelled as the service's ($($labelled -join ' ')), and vCenter names none" }
  if ($labelled.Count -eq 1) { return $labelled[0] }
  return ''
}

# --- The service ----------------------------------------------------------------------------------
function Add-Service([string]$Ver) {
  $content = [Convert]::ToBase64String($package)
  $r = Invoke-Api GET "/vcenter/namespace-management/supervisor-services/$ServiceId"
  if (Test-Ok $r) {
    if (Test-Ok (Invoke-Api GET "/vcenter/namespace-management/supervisor-services/$ServiceId/versions/$Ver")) {
      Write-Note "vCenter has version $Ver of the service"
      return
    }
    Write-Step "Adding version $Ver of the service to vCenter"
    $r = Invoke-Api POST "/vcenter/namespace-management/supervisor-services/$ServiceId/versions" (ConvertTo-JsonText @{ carvel_spec = @{ content = $content } })
    if (-not (Test-Ok $r)) { Stop-Install "vCenter refused the version: $(Get-ReplyError $r)" }
  } else {
    if ($r.Status -ne 404) { Stop-Install "reading the service from vCenter: $(Get-ReplyError $r)" }
    Write-Step "Adding the service to vCenter, version $Ver"
    $r = Invoke-Api POST /vcenter/namespace-management/supervisor-services (ConvertTo-JsonText @{ carvel_spec = @{ version_spec = @{ content = $content } } })
    if (-not (Test-Ok $r)) { Stop-Install "vCenter refused the service: $(Get-ReplyError $r)" }
  }
}
# Get-PackageDefault KEY: the default of a top-level setting in the Supervisor Service file
function Get-PackageDefault([string]$Key) {
  $text = [Text.Encoding]::UTF8.GetString($package)
  if ($text -match "(?m)^ *${Key}: *(.*?) *\r?$") { return ($Matches[1] -replace '^"(.*)"$', '$1' -replace "^'(.*)'$", '$1') }
  return ''
}
# Get-ImageRepository IMAGE: IMAGE without its digest and its tag: the registry, with its port, and
# the whole path
function Get-ImageRepository([string]$Image) { return (($Image -replace '@.*$', '') -replace ':[^:/]*$', '') }
# Get-InstalledSetting TEXT KEY: a setting in the configuration vCenter recorded for the installed
# service (JSON as this script sends it, or YAML): requiredPrivilege, toolboxImage,
# idleSignOutMinutes or vcenter.address. '' if it has none. Throws if it cannot tell: it reads
# YAML with each setting on a line of its own, and its value there too (vcenter may also be a flow
# mapping, {host: a, address: b}), and takes anything else for unreadable.
function Get-InstalledSetting([string]$Text, [string]$Key) {
  if ($Text.TrimStart().StartsWith('{')) {
    $v = ConvertFrom-Json $Text
    foreach ($part in $Key -split '\.') {
      if ($null -eq $v) { break }
      if (-not ($v -is [Management.Automation.PSCustomObject])) { throw 'not an object' }
      $v = $v.$part
    }
    if ($null -eq $v) { return '' }
    if ($v -is [string] -or $v -is [int] -or $v -is [long]) { return [string]$v }
    throw 'not a value'
  }
  $value = ''; $n = 0; $top = ''; $whole = $false; $indent = 0
  $nested = ($Key -ceq 'vcenter.address')
  if ($nested) {
    # vcenter as a flow mapping, its lines joined: one value for each key, then nothing more.
    $flow = '(?m)^vcenter: *(\{.*(\r?\n +.*)*)'
    $m = [regex]::Matches($Text, $flow)
    if ($m.Count -gt 0) {
      $pair = '(?<k>[A-Za-z][A-Za-z0-9_-]*): *(?<v>"(?:[^"\\]|\\.)*"|''(?:[^'']|'''')*''|[^\]\[,{}"''#]*) *'
      $one = [regex]::Match(($m[0].Groups[1].Value -replace '\r?\n', ''), "^\{ *(?:$pair(?:, *|(?=\})))*\} *$")
      if (-not $one.Success -or $m.Count -gt 1) { throw 'not a mapping' }
      for ($i = 0; $i -lt $one.Groups['k'].Captures.Count; $i++) {
        if ($one.Groups['k'].Captures[$i].Value -cne 'address') { continue }
        if ($n++) { throw 'twice' }
        $value = ConvertFrom-YamlValue $one.Groups['v'].Captures[$i].Value
      }
      $Text = [regex]::Replace($Text, $flow, 'vcenter:')
    }
  }
  $lines = @($Text -split "`r?`n")
  for ($i = 0; $i -lt $lines.Count; $i++) {
    $l = $lines[$i]
    if ($l -match '^ *(#.*)?$' -or ($i -eq 0 -and $l -match '^--- *$')) { continue }
    if ($l -match '^([A-Za-z][A-Za-z0-9_-]*):( .*)?$') {
      $top = $Matches[1]; $rest = [string]$Matches[2]; $whole = $false; $indent = 0
      if ($top -ceq $Key) { if ($n++) { throw 'twice' }; $value = ConvertFrom-YamlValue $rest }
      if ($nested -and $top -ceq 'vcenter' -and (ConvertFrom-YamlValue $rest)) { throw 'not a mapping' }
      continue
    }
    # A line under a top-level one. One under a value that was read would be more of that value.
    if ($l -notmatch '^( +)(.*)$' -or -not $top) { throw 'not a mapping' }
    $depth = $Matches[1].Length; $rest = $Matches[2]
    if ($top -ceq $Key) { throw 'several lines' }
    if (-not $nested -or $top -cne 'vcenter') { continue }
    if (-not $indent) { $indent = $depth }
    if ($depth -lt $indent -or ($depth -gt $indent -and $whole)) { throw 'several lines' }
    if ($depth -gt $indent) { continue }
    $whole = $false
    if ($rest -cmatch '^address:( .*)?$') {
      $rest = [string]$Matches[1]
      if ($n++) { throw 'twice' }
      $value = ConvertFrom-YamlValue $rest; $whole = $true
    }
  }
  if (-not $top) { throw 'no settings' }
  return $value
}
# ConvertFrom-YamlValue TEXT: the value in TEXT, the rest of a line after a key. Throws if it is not
# a plain or quoted one.
function ConvertFrom-YamlValue([string]$Text) {
  $t = $Text.TrimStart(' ')
  if ($t -match '^"([^"\\]*)" *( #.*)?$' -or $t -match "^'([^']*)' *( #.*)?`$") { return $Matches[1] }
  if ($t.StartsWith('#')) { return '' }
  $t = ($t -replace ' +#.*$', '').TrimEnd(' ')
  if ($t -match '^[^A-Za-z0-9~_.:/-]' -or $t -match ': ') { throw 'not a plain value' }
  if ($t -ceq 'null' -or $t -ceq '~') { return '' }
  return $t
}
# Get-Kept TEXT KEY OPTION: the installed service's KEY. If it cannot be read, the run ends here, with
# nothing changed, rather than reset it without a word.
function Get-Kept([string]$Text, [string]$Key, [string]$Option) {
  try {
    $v = Get-InstalledSetting $Text $Key
    if ($v -match '\p{Cc}') { throw 'control characters' }
    return $v
  } catch {
    Stop-Install ("cannot read $Key in the settings vCenter keeps for the installed service, so an upgrade could lose it. " +
      "Nothing changed. Pass $Option to set it, or -ResetSettings, with every option you need, to start from this version's defaults.")
  }
}
# Set-KeptSettings: on an upgrade, the settings given at the last install or upgrade that this run
# does not give again are kept, rather than reset to the new version's defaults without a word. The
# toolbox image is kept only if it comes from another repository than the new version's: one from
# the same repository may be the last version's default, so it moves, after asking.
function Set-KeptSettings {
  $r = Invoke-Api GET "/vcenter/namespace-management/supervisors/$($run.sup)/supervisor-services/$ServiceId"
  if (-not (Test-Ok $r)) {
    if ($r.Status -ne 404) { Stop-Install "reading the service on the Supervisor: $(Get-ReplyError $r)" }
    return # not installed: a first install
  }
  if ($ResetSettings) { Write-Note '-ResetSettings: this run''s options and the new version''s defaults only'; return }
  try { $config = [string](ConvertFrom-Json $r.Text).yaml_service_config -replace '\s', '' }
  catch { Stop-Install "vCenter's answer about the service is not one this installer knows: nothing changed" }
  if (-not $config) { Write-Note 'vCenter keeps no settings for the installed service'; return }
  # What is not text in base64 leaves nothing, which Get-Kept cannot read.
  try { $text = (New-Object Text.UTF8Encoding $false, $true).GetString([Convert]::FromBase64String($config)) } catch { $text = '' }
  if (-not $run.address) {
    $v = Get-Kept $text 'vcenter.address' '-VCenterAddress'
    if ($v) {
      $run.address = $v
      Write-Note "keeping -VCenterAddress $v from the last install (-ResetSettings drops it)"
    }
  }
  if (-not $run.privilege) {
    $d = Get-PackageDefault 'requiredPrivilege'
    $v = Get-Kept $text 'requiredPrivilege' '-Privilege'
    if ($v -and $v -cne $d) {
      $run.privilege = $v
      Write-Note "keeping -Privilege $v from the last install (this version's default: $d)"
    }
  }
  if (-not $run.idle) {
    $d = Get-PackageDefault 'idleSignOutMinutes'
    $v = Get-Kept $text 'idleSignOutMinutes' '-IdleSignOut'
    if ($v -notmatch '^[0-9]{0,3}$') { Stop-Install "the installed service's idleSignOutMinutes is $v, not minutes: nothing changed. Pass -IdleSignOut." }
    if ($v -and $v -ne $d) {
      $run.idle = $v
      Write-Note "keeping -IdleSignOut $v from the last install (this version's default: $d)"
    }
  }
  if ($run.toolboxImage) { return }
  $d = Get-PackageDefault 'toolboxImage'
  $v = Get-Kept $text 'toolboxImage' '-ToolboxImage'
  if (-not $v) { return }
  $from = Get-ImageRepository $v; $to = Get-ImageRepository $d
  if ($v -cnotmatch '@sha256:[0-9a-f]{64}$') {
    Write-Note "not keeping the users' toolbox image $v, which has no digest: it becomes $d"
  } elseif ($from -cne $to) {
    $run.toolboxImage = $v
    Write-Note "keeping -ToolboxImage $v from the last install (this version's default: $d)"
  } elseif (($v -split '@')[-1] -cne ($d -split '@')[-1]) {
    if (Confirm-Change "The users' toolbox image is $v. Move it to this version's ${d}? (Pass -ToolboxImage to choose.)") {
      Write-Note "moving the users' toolbox image from $v to $d"
    } else {
      $run.toolboxImage = $v
      Write-Note "keeping -ToolboxImage $v"
    }
  }
}
# Get-ServiceConfig: the service's values (JSON is YAML), base64
function Get-ServiceConfig {
  $values = [ordered]@{
    vcenter    = [ordered]@{ host = $vc; address = [string]$run.address; caBundle = $run.trustedPem }
    supervisor = [ordered]@{ endpoint = $run.endpoint }
  }
  if ($run.privilege) { $values.requiredPrivilege = $run.privilege }
  if ($run.toolboxImage) { $values.toolboxImage = $run.toolboxImage }
  if ($run.idle) { $values.idleSignOutMinutes = [int]$run.idle }
  return [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes((ConvertTo-JsonText $values)))
}
# Send-ServiceChange METHOD PATH BODY WHAT: a change to the installed service; a version just added
# may not have its signature check recorded yet, so that is retried
function Send-ServiceChange([string]$Method, [string]$Path, [string]$Body, [string]$What) {
  for ($try = 1; ; $try++) {
    $r = Invoke-Api $Method $Path $Body
    if ((Test-Ok $r) -or $try -ge 9 -or $r.Text -notmatch 'signature verification') { return $r }
    Write-Note "vCenter is still checking $What (try $try); waiting 20 s"
    Start-Sleep -Seconds 20
  }
}
function Install-Service([string]$Ver) {
  $config = Get-ServiceConfig
  $path = "/vcenter/namespace-management/supervisors/$($run.sup)/supervisor-services"
  $r = Invoke-Api GET "$path/$ServiceId"
  if (Test-Ok $r) {
    Write-Step "Upgrading the service on the Supervisor to $Ver"
    $r = Send-ServiceChange PUT "$path/$ServiceId" (ConvertTo-JsonText ([ordered]@{ version = $Ver; yaml_service_config = $config; accept_unverified_service = $true })) 'the new version'
    if (Test-Ok $r) { return }
    if ($r.Text -match 'not compatible') {
      Stop-Install ("vCenter refused the upgrade to ${Ver}: it upgrades only to a newer version than the installed one " +
        '(a pre-release, such as 1.2.0-rc.1, is older than 1.2.0). Remove it first to go back to an older version.')
    }
    Stop-Install "vCenter refused the upgrade: $(Get-ReplyError $r)"
  }
  if ($r.Status -ne 404) { Stop-Install "reading the service on the Supervisor: $(Get-ReplyError $r)" }
  Write-Step 'Installing the service on the Supervisor'
  $r = Send-ServiceChange POST $path (ConvertTo-JsonText ([ordered]@{ supervisor_service = $ServiceId; version = $Ver; yaml_service_config = $config; accept_unverified_service = $true })) 'the service'
  if (-not (Test-Ok $r)) { Stop-Install "vCenter refused the install: $(Get-ReplyError $r)" }
}
function Wait-Configured([string]$Ver) {
  Write-Step 'Waiting for the Supervisor to configure the service'
  $state = ''
  for ($i = 0; $i -lt 90; $i++) {
    $r = Invoke-Api GET "/vcenter/namespace-management/supervisors/$($run.sup)/supervisor-services/$ServiceId"
    if (Test-Ok $r) {
      $s = ConvertFrom-Json $r.Text
      $state = "$($s.config_status) $($s.current_version)"
      if ($state -eq "CONFIGURED $Ver") { Write-Note 'configured'; return }
      if ($s.config_status -eq 'ERROR') { Stop-Install "the Supervisor could not configure the service: $(ConvertTo-JsonText $s.messages)" }
    }
    Start-Sleep -Seconds 10
  }
  Stop-Install "the service is not configured after 15 minutes ($state)"
}
# Find-PluginServer: the service's vSphere Namespace, the plugin server's address, and its
# certificate as it published it there, in $run
function Find-PluginServer {
  Write-Step 'Finding the plugin server'
  $run.ns = ''; $run.address = ''; $pem = ''
  for ($i = 0; $i -lt 60; $i++) {
    $run.ns = Get-ServiceNamespace
    if ($run.ns) {
      $run.address = Get-LoadBalancerAddress (Get-Kube "/api/v1/namespaces/$($run.ns)/services/vks-terminal-vcenter")
      $cm = Get-Kube "/api/v1/namespaces/$($run.ns)/configmaps/vks-terminal-vcenter-certificate"
      $pem = ''
      if ($cm -and $cm.data) { $pem = [string]$cm.data.'tls.crt' }
      if ($run.address -and $pem -match 'BEGIN CERTIFICATE') { break }
    }
    Start-Sleep -Seconds 10
  }
  if (-not $run.ns) { Stop-Install "the service has no vSphere Namespace ($NamespacePrefix...) on the Supervisor" }
  if (-not $run.address) { Stop-Install "Service vks-terminal-vcenter in $($run.ns) has no load balancer address after 10 minutes" }
  $certs = ConvertFrom-Pem $pem
  if ($certs.Count -eq 0) { Stop-Install "the server in $($run.ns) has not published its certificate (is it running?)" }
  $run.serverPem = $pem
  $run.serverCert = $certs[0]
  Write-Note "vSphere Namespace $($run.ns), address $($run.address), certificate $(Get-Fingerprint $run.serverCert)"
}
# Test-PluginServer: the plugin server answers with the certificate it published
function Test-PluginServer {
  $pin = [VksInstall1.Http]::Sha256($run.serverCert.RawData, '')
  $r = Invoke-Https GET "https://$($run.address)/plugin.json" (New-Trust pin -Pin $pin) -Timeout 30
  if (-not (Test-Ok $r)) { Stop-Install "https://$($run.address)/plugin.json did not answer with the server's certificate ($(Get-ReplyError $r))" }
  try { $m = ConvertFrom-Json $r.Text } catch { $m = $null }
  if (-not $m -or -not $m.manifestVersion) { Stop-Install "https://$($run.address)/plugin.json is not a plugin manifest" }
}
# Get-Extension: the plugin's registration, or nothing. For none, vCenter answers FindExtension with
# an empty body.
function Get-Extension {
  $t = (Invoke-Vim FindExtension (ConvertTo-JsonText @{ extensionKey = $ExtensionKey })).Trim()
  if (-not $t -or $t -eq 'null') { return $null }
  return (ConvertFrom-Json $t)
}
# Register-Plugin VERSION: registers (or updates) the vSphere Client plugin, at the plugin server
function Register-Plugin([string]$Ver) {
  # The vSphere Client deploys only plugins with a numeric version: a pre-release, such as
  # 1.2.0-rc.1, registers as 1.2.0.
  $plain = ($Ver -split '[-+]')[0]
  if ($plain -notmatch '^[0-9]+\.[0-9]+\.[0-9]+$') { Stop-Install "cannot make a plugin version of $Ver" }
  $url = "https://$($run.address)/plugin.json"
  $method = 'RegisterExtension'
  if ($null -ne (Get-Extension)) { $method = 'UpdateExtension' }
  Write-Step "Registering the vSphere Client plugin ($method), version $plain, at $url"
  $now = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ', [Globalization.CultureInfo]::InvariantCulture)
  $d = [ordered]@{ _typeName = 'Description'; label = 'VKS Terminal'; summary = 'A terminal with kubectl and k9s, acting as the signed-in vSphere administrator' }
  $body = [ordered]@{ extension = [ordered]@{
      _typeName = 'Extension'; key = $ExtensionKey; version = $plain; description = $d; company = 'VKS Terminal'
      lastHeartbeatTime = $now; shownInSolutionManager = $false
      client = @([ordered]@{ _typeName = 'ExtensionClientInfo'; version = $plain; description = $d; company = 'VKS Terminal'
          type = 'vsphere-client-remote'; url = $url })
      server = @([ordered]@{ _typeName = 'ExtensionServerInfo'; url = $url; description = $d; company = 'VKS Terminal'
          type = 'HTTPS'; adminEmail = @('noreply@github.com'); serverCertificate = $run.serverPem })
    } }
  [void](Invoke-Vim $method (ConvertTo-JsonText $body))
  Write-Note 'registered: reload the vSphere Client; VKS Terminal is in its main menu'
}
# Get-InstalledVersion: the version of the service installed on the Supervisor, or nothing
function Get-InstalledVersion {
  $r = Invoke-Api GET "/vcenter/namespace-management/supervisors/$($run.sup)/supervisor-services/$ServiceId"
  if (Test-Ok $r) { return [string](ConvertFrom-Json $r.Text).current_version }
  return ''
}

# --- What was asked -------------------------------------------------------------------------------
try {
  Connect-VCenter
  Find-Supervisor
  Get-TrustedRoots
  $sup = $run.sup
  switch ($mode) {
    'install' {
      Write-Note "$Product is not signed by Broadcom: vCenter installs it as an unverified Supervisor Service."
      Assert-OneSupervisor
      Set-KeptSettings
      if (-not (Confirm-Change "Install $Product $serviceVersion on Supervisor $($run.supName), and register its plugin in vCenter ${vc}?")) { Stop-Install 'nothing changed' }
      Add-Service $serviceVersion
      Install-Service $serviceVersion
      Wait-Configured $serviceVersion
      Connect-Supervisor
      Find-PluginServer
      Test-PluginServer
      Register-Plugin $serviceVersion
    }
    'register' {
      $installed = Get-InstalledVersion
      if (-not $installed) { Stop-Install "the service is not installed on Supervisor $($run.supName)" }
      Assert-OneSupervisor
      Connect-Supervisor
      Find-PluginServer
      Test-PluginServer
      if (-not (Confirm-Change "Register the vSphere Client plugin of $Product $installed, at https://$($run.address), in vCenter ${vc}?")) { Stop-Install 'nothing changed' }
      Register-Plugin $installed
    }
    'status' {
      # Everything VKS Terminal for vCenter makes, wherever it is: on each Supervisor, in vCenter, the
      # plugin, and every object in the service's vSphere Namespace.
      $path = "/vcenter/namespace-management/supervisors/$sup/supervisor-services/$ServiceId"
      if (Test-Exists $path) {
        try { $s = ConvertFrom-Json $run.found.Text } catch { $s = $null }
        if (-not $s -or -not ($s.config_status -is [string]) -or -not $s.config_status) {
          Stop-Install "vCenter's answer about the service is not one this installer knows: $($run.found.Text)"
        }
        Write-Step "Service: $($s.config_status), version $(if ($s.current_version) { $s.current_version } else { '?' }), on Supervisor $($run.supName)"
      } else {
        Write-Step "Service: not installed on Supervisor $($run.supName)"
      }
      $others = @(Get-InstalledElsewhere)
      foreach ($o in $others) { Write-Note "also installed on Supervisor $o, which it does not support: one Supervisor per vCenter (-Remove -Supervisor $o)" }
      if ($others.Count -eq 0 -and $run.supervisors.Count -gt 1) { Write-Note 'not installed on any other Supervisor' }
      $service = "/vcenter/namespace-management/supervisor-services/$ServiceId"
      if (Test-Exists $service) {
        $r = Invoke-Api GET "$service/versions"
        if (-not (Test-Ok $r)) { Stop-Install "could not read the service's versions in vCenter: $(Get-ReplyError $r)" }
        $versions = @((ConvertFrom-Json $r.Text) | ForEach-Object { $_.version }) -join ', '
        Write-Step "In vCenter: the service $ServiceId, versions $(if ($versions) { $versions } else { 'none' })"
      } else {
        Write-Step "In vCenter: no service $ServiceId"
      }
      $e = Get-Extension
      if ($null -eq $e) { Write-Step 'Plugin: not registered' }
      else { Write-Step "Plugin: registered, version $($e.version), $(@($e.client)[0].url)" }
      Connect-Supervisor
      $n = Get-ServiceNamespace
      if ($n) {
        $ip = Get-LoadBalancerAddress (Get-Kube "/api/v1/namespaces/$n/services/vks-terminal-vcenter")
        Write-Step "vSphere Namespace $n, address $(if ($ip) { $ip } else { 'none' })"
        Show-Sweep $n (Invoke-Sweep $n "could not list what is in $n")
      } else {
        Write-Step "vSphere Namespace: none on Supervisor $($run.supName)"
      }
    }
    'remove' {
      Connect-Supervisor
      $n = Get-ServiceNamespace
      # Whether the service is installed here and elsewhere, asked before anything changes: an
      # answer that is neither "here" nor "not found" stops the run with nothing removed.
      $path = "/vcenter/namespace-management/supervisors/$sup/supervisor-services/$ServiceId"
      $service = "/vcenter/namespace-management/supervisor-services/$ServiceId"
      $installed = Test-Exists $path
      $others = @(Get-InstalledElsewhere)
      if (-not $installed -and -not $n -and $others.Count -gt 0) {
        Stop-Install "Supervisor $($run.supName) does not have the service; Supervisor $($others -join ', ') does. Nothing changed: pass -Supervisor with that one."
      }
      # The plugin and the service in vCenter serve every Supervisor: they go only with the last one.
      $shared = ''
      if ($others.Count -eq 0) {
        $shared = ', unregister its plugin'
        if (-not $KeepService) { $shared += ', then delete the service from vCenter' }
      }
      if (-not (Confirm-Change "Remove $Product from Supervisor $($run.supName): delete every user's toolbox pod, uninstall the service, delete what is left of it in its vSphere Namespace$($shared)?")) { Stop-Install 'nothing changed' }
      if ($others.Count -eq 0 -and $null -ne (Get-Extension)) {
        Write-Step 'Unregistering the vSphere Client plugin'
        [void](Invoke-Vim UnregisterExtension (ConvertTo-JsonText @{ extensionKey = $ExtensionKey }))
      }
      if ($installed) {
        if ($n) {
          Write-Step "Deleting the toolbox pods in $n"
          # So that the tokens in them go first; what fails here is tried again below.
          [void](Remove-Objects $n -Once)
        }
        Write-Step 'Uninstalling the service from the Supervisor'
        $r = Invoke-Api DELETE $path
        if (-not (Test-Ok $r)) { Stop-Install "vCenter refused the uninstall: $(Get-ReplyError $r)" }
        if (-not (Wait-Until 90 10 { -not (Test-Exists $path) })) { Stop-Install 'the service is still on the Supervisor after 15 minutes' }
      }
      $left = @()
      $found = $null
      if ($n) {
        # The Supervisor keeps the service's vSphere Namespace; the server's own objects go, and then
        # anything else of VKS Terminal's that a sweep of every type finds there.
        Write-Step "Deleting the server's certificate and key, and any toolbox pod left, from $n"
        $left = Remove-Objects $n @('secrets/vks-terminal-vcenter-tls', 'configmaps/vks-terminal-vcenter-certificate')
        Write-Step "Checking every object in $n"
        $why = "could not list what is left in $n (run -Remove again once it can)"
        $found = Invoke-Sweep $n $why
        if ($found.ours.Count -gt 0) {
          Write-Step "Deleting what else is left of $Product in $n"
          $left = Remove-Objects $n $found.ours
          $found = Invoke-Sweep $n $why
        }
        # What is left: what could not be deleted, with the reason, then what the sweep still finds.
        foreach ($o in $found.ours) {
          if (-not @($left | Where-Object { $_.StartsWith("${o}:") })) { $left += "${o}: still there" }
        }
        foreach ($u in (Get-UncheckedProductTypes $found.unchecked)) { $left += "$u (could not be listed, so it could not be checked)" }
      }
      if ($others.Count -eq 0) {
        if ($null -ne (Get-Extension)) { $left += "the vSphere Client plugin ${ExtensionKey}: still registered" }
        if (-not $KeepService -and (Test-Exists $service)) {
          Write-Step 'Deleting the service from vCenter'
          $versions = ConvertFrom-Json (Invoke-Api GET "$service/versions").Text
          foreach ($v in $versions) {
            [void](Invoke-Api PATCH "$service/versions/$($v.version)?action=deactivate")
            $r = Invoke-Api DELETE "$service/versions/$($v.version)"
            if (-not (Test-Ok $r)) { Stop-Install "vCenter refused to delete version $($v.version): $(Get-ReplyError $r)" }
          }
          [void](Invoke-Api PATCH "$($service)?action=deactivate")
          $r = Invoke-Api DELETE $service
          if (-not (Test-Ok $r)) { Stop-Install "vCenter refused to delete the service: $(Get-ReplyError $r)" }
          if (Test-Exists $service) { $left += "the service $ServiceId in vCenter: still there" }
        }
        if ($KeepService) { Write-Note "-KeepService: vCenter keeps the service $ServiceId and its versions" }
      } else {
        foreach ($o in $others) {
          $left += "the service on Supervisor ${o}: remove it there with -Remove -Supervisor $o (until then, the plugin and the service in vCenter stay, for it)"
        }
      }
      if ($n) {
        Write-Note "The Supervisor keeps the service's vSphere Namespace, $n"
        if ($found.theirs.Count -gt 0) {
          Write-Note "Left alone in $n, as not VKS Terminal's (the Supervisor's, or someone else's):"
          foreach ($o in $found.theirs) { Write-Note "  $o" }
        }
        $ours = Get-UncheckedProductTypes $found.unchecked
        $other = @($found.unchecked | Where-Object { $ours -notcontains $_ })
        if ($other.Count -gt 0) {
          Write-Note "Types that could not be listed in $n, which VKS Terminal does not make:"
          foreach ($o in $other) { Write-Note "  $o" }
        }
      }
      if ($left.Count -gt 0) {
        Write-Step 'Not everything is removed. Left:'
        foreach ($l in $left) { Write-Note $l }
        Stop-Install ("could not remove everything (a toolbox pod can still hold its user's tokens): once the cause is " +
          'fixed, or the Supervisor answers again, run -Remove again')
      }
      Write-Step "Removed: nothing of $Product is left in vCenter$(if ($n) { ", on Supervisor $($run.supName) or in $n" })"
    }
  }
} finally {
  # Whatever ends the run signs its vCenter sessions out.
  Disconnect-VCenter
}
} @args
} catch {
  # This script's own errors are one line, "install-vks-terminal: ..."; others say where they arose.
  $m = $_.Exception.Message
  if ($_.Exception -is [Management.Automation.ParameterBindingException]) { $m = "install-vks-terminal: $m -Help lists the options." }
  elseif ($m -notmatch '^install-vks-terminal: ') { $m = "install-vks-terminal: $m`n$($_.InvocationInfo.PositionMessage)" }
  $Host.UI.WriteErrorLine($m)
  # Run as a file, it exits 1; piped to iex, it leaves the session open.
  if ({}.File) { exit 1 }
}
