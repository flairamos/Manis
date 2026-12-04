; Manis Agent installer (Inno Setup 6)
; 编译前修改 ServerURL 为你的信令服务器地址，例如 wss://remote.example.com/ws
#define MyAppName "Manis Agent"
#define MyAppVersion "0.1.0"
#define MyAppPublisher "Manis"
#define ServerURL "ws://127.0.0.1:8080/ws"

[Setup]
AppId={{B7F4A1C2-3D4E-4F60-9A8B-1234567890AB}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
DefaultDirName={autopf}\Manis
DefaultGroupName=Manis
DisableProgramGroupPage=yes
OutputDir=..\dist
OutputBaseFilename=manis-agent-setup-{#MyAppVersion}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
PrivilegesRequired=admin
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
UninstallDisplayIcon={app}\manis-agent.exe

[Files]
Source: "..\dist\manis-agent.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\dist\manis-viewer.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\README.md"; DestDir: "{app}"; Flags: ignoreversion isreadme

[Icons]
Name: "{group}\Manis 被控端状态"; Filename: "http://127.0.0.1:8787"
Name: "{group}\Manis 控制端"; Filename: "{app}\manis-viewer.exe"
Name: "{userstartup}\Manis Agent"; Filename: "{app}\manis-agent.exe"; Parameters: "-server ""{#ServerURL}"""; WorkingDir: "{app}"

[Run]
Filename: "netsh"; Parameters: "advfirewall firewall add rule name=""Manis Agent"" dir=in action=allow program=""{app}\manis-agent.exe"" enable=yes profile=any"; Flags: runhidden; StatusMsg: "正在添加 Windows 防火墙规则..."
Filename: "{app}\manis-agent.exe"; Parameters: "-server ""{#ServerURL}"""; WorkingDir: "{app}"; Description: "启动 Manis 被控端"; Flags: nowait postinstall skipifsilent

[UninstallRun]
Filename: "netsh"; Parameters: "advfirewall firewall delete rule name=""Manis Agent"""; Flags: runhidden
