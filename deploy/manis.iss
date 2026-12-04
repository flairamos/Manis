; Manis desktop installer (Inno Setup 6)
#define MyAppName "Manis"
#define MyAppVersion "2.0.0"
#define MyAppPublisher "FlairAmos"
#define MyAppExeName "manis.exe"

[Setup]
AppId={{B7F4A1C2-3D4E-4F60-9A8B-1234567890AB}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
DefaultDirName={autopf}\Manis
DefaultGroupName=Manis
DisableProgramGroupPage=yes
OutputDir=..\dist
OutputBaseFilename=manis-setup-{#MyAppVersion}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
PrivilegesRequired=admin
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
UninstallDisplayIcon={app}\{#MyAppExeName}
SetupIconFile=..\internal\desktop\manis.ico

[Tasks]
Name: "autostart"; Description: "开机自动启动 Manis"; GroupDescription: "启动选项："
Name: "desktopicon"; Description: "创建桌面快捷方式"; GroupDescription: "快捷方式："

[Files]
Source: "..\dist\manis.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\dist\manis-server.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\dist\manis-agent.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\dist\manis-viewer.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\README.md"; DestDir: "{app}"; Flags: ignoreversion isreadme

[Icons]
Name: "{group}\Manis"; Filename: "{app}\{#MyAppExeName}"
Name: "{group}\卸载 Manis"; Filename: "{uninstallexe}"
Name: "{autodesktop}\Manis"; Filename: "{app}\{#MyAppExeName}"; Tasks: desktopicon

[Registry]
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "Manis"; ValueData: """{app}\{#MyAppExeName}"""; Flags: uninsdeletevalue; Tasks: autostart

[Run]
Filename: "netsh"; Parameters: "advfirewall firewall add rule name=""Manis"" dir=in action=allow program=""{app}\{#MyAppExeName}"" enable=yes profile=any"; Flags: runhidden; StatusMsg: "正在添加 Windows 防火墙规则..."
Filename: "{app}\{#MyAppExeName}"; WorkingDir: "{app}"; Description: "启动 Manis"; Flags: nowait postinstall skipifsilent

[UninstallRun]
Filename: "netsh"; Parameters: "advfirewall firewall delete rule name=""Manis"""; Flags: runhidden
