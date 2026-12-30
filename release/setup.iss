; runwhp-setup.exe, for Inno Setup 6.7: a wizard around the same setup that
; install.ps1 runs. It unpacks a release into its temporary folder and has the
; runwhp there install itself, as "runwhp setup" does, for this user alone,
; with no administrator's rights. What is installed, its entry in Installed
; apps and its removal are that setup's, so the two ways mix.
;
;   ISCC.exe /DVersion=0.63.0 /DFrom=...\out\release\runwhp /O...\out\release release\setup.iss

#ifndef Version
  #error Version is not given
#endif
#ifndef From
  #error From, the folder with the release's files, is not given
#endif

[Setup]
AppName=runwhp
AppVersion={#Version}
AppVerName=runwhp {#Version}
AppPublisher=The runwhp authors
AppPublisherURL=https://github.com/quasidock/runwhp
VersionInfoVersion={#Version}
VersionInfoDescription=Installs runwhp, containers without administrator rights
OutputBaseFilename=runwhp-setup
DefaultDirName={code:Location}
PrivilegesRequired=lowest
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
Uninstallable=no
CloseApplications=no
DisableProgramGroupPage=yes
DisableDirPage=no
DisableWelcomePage=no
WizardStyle=modern
Compression=lzma2/max
SolidCompression=yes
; The same files give the same installer.
TimeStampsInUTC=yes

[Messages]
WelcomeLabel2=This installs [name/ver] for you alone, without administrator rights. Containers that run now go on running.
PreparingDesc=Setup is installing runwhp.

[Tasks]
Name: path; Description: "Put runwhp on your PATH"
Name: hypervisor; Description: "Turn the Windows Hypervisor Platform on if it is off. Windows asks for an administrator's consent, and has to be restarted afterwards"

[Files]
Source: "{#From}\*"; Flags: dontcopy

[Code]
var
  Said: String;

{ Where runwhp is installed, or will be. }
function Location(Param: String): String;
var
  Key: String;
begin
  Key := 'Software\Microsoft\Windows\CurrentVersion\Uninstall\runwhp';
  if GetEnv('RUNWHP_SETUP_KEY') <> '' then { tests have keys of their own }
    Key := GetEnv('RUNWHP_SETUP_KEY') + '\Uninstall\runwhp';
  if not RegQueryStringValue(HKCU, Key, 'InstallLocation', Result) or (Result = '') then
    Result := ExpandConstant('{localappdata}\Programs\runwhp');
end;

function Joined(Lines: TArrayOfString): String;
var
  I: Integer;
begin
  Result := '';
  for I := 0 to GetArrayLength(Lines) - 1 do
    Result := Result + Lines[I] + #13#10;
end;

{ What this returns, if anything, is why nothing was installed. }
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Flags: String;
  Code: Integer;
  Output: TExecOutput;
begin
  Result := '';
  ExtractTemporaryFiles('*');
  Flags := 'setup --dir "' + RemoveBackslashUnlessRoot(ExpandConstant('{app}')) + '"';
  if not WizardIsTaskSelected('path') then
    Flags := Flags + ' --no-path';
  if WizardIsTaskSelected('hypervisor') then
    Flags := Flags + ' --enable'
  else
    Flags := Flags + ' --no-enable';
  if not ExecAndCaptureOutput(ExpandConstant('{tmp}\runwhp.exe'), Flags, ExpandConstant('{tmp}'), SW_HIDE, ewWaitUntilTerminated, Code, Output) then
    Result := 'runwhp.exe could not be started: ' + SysErrorMessage(Code) + #13#10#13#10 +
      'An antivirus may have taken it. See https://github.com/quasidock/runwhp#windows-defender'
  else begin
    Said := Joined(Output.StdOut);
    Log(Said);
    if Code <> 0 then
      Result := Joined(Output.StdErr) + Said;
  end;
end;

procedure CurPageChanged(CurPageID: Integer);
begin
  if CurPageID = wpFinished then
    WizardForm.FinishedLabel.Caption := Said;
end;
