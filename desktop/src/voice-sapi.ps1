# Overkill voice helper: offline speech recognition (wake word + dictation) and
# speech synthesis through System.Speech (SAPI). Talks newline-delimited JSON.
#   stdin  : {"cmd":"listen","mode":"wake"|"dictate","wake":"hey overkill"} | {"cmd":"stop"}
#            {"cmd":"speak","text":"...","rate":0} | {"cmd":"stopSpeaking"} | {"cmd":"voices"} | {"cmd":"quit"}
#   stdout : {"event":"ready"|"listening"|"idle"|"wake"|"partial"|"final"|"utterance"|
#             "speaking"|"spoken"|"voices"|"error"|"bye", ...}
$ErrorActionPreference = 'Stop'
Set-StrictMode -Off

$utf8 = New-Object System.Text.UTF8Encoding $false
try { [Console]::OutputEncoding = $utf8 } catch { }

function Send-Event([hashtable]$obj) {
  $line = ConvertTo-Json -InputObject $obj -Compress -Depth 6
  [Console]::Out.WriteLine($line)
  [Console]::Out.Flush()
}

function Send-Error([string]$message) { Send-Event @{ event = 'error'; message = $message } }

try {
  Add-Type -AssemblyName System.Speech
} catch {
  Send-Event @{ event = 'ready'; recognizer = $false; microphone = $false; voices = @(); message = 'System.Speech is not available.' }
  Send-Error ('System.Speech could not be loaded: ' + $_.Exception.Message)
  exit 2
}

# ---- stdin reader on a background runspace (so recognition events keep firing) ----
$queue = New-Object 'System.Collections.Concurrent.ConcurrentQueue[string]'
$readerRs = [runspacefactory]::CreateRunspace()
$readerRs.Open()
$readerRs.SessionStateProxy.SetVariable('q', $queue)
$readerPs = [powershell]::Create()
$readerPs.Runspace = $readerRs
[void]$readerPs.AddScript({
  $reader = New-Object System.IO.StreamReader([Console]::OpenStandardInput(), (New-Object System.Text.UTF8Encoding $false))
  while ($true) {
    $l = $reader.ReadLine()
    if ($null -eq $l) { break }
    $q.Enqueue($l)
  }
  $q.Enqueue('{"cmd":"__eof"}')
})
$readerHandle = $readerPs.BeginInvoke()

# ---- synthesizer ----
$synth = $null
$voiceNames = @()
try {
  $synth = New-Object System.Speech.Synthesis.SpeechSynthesizer
  try { $synth.SetOutputToDefaultAudioDevice() } catch { }
  $voiceNames = @($synth.GetInstalledVoices() | Where-Object { $_.Enabled } | ForEach-Object { $_.VoiceInfo.Name })
  Register-ObjectEvent -InputObject $synth -EventName SpeakStarted -SourceIdentifier 'ok.speakStarted' | Out-Null
  Register-ObjectEvent -InputObject $synth -EventName SpeakCompleted -SourceIdentifier 'ok.speakCompleted' | Out-Null
} catch {
  $synth = $null
}

# ---- recognizer ----
$engine = $null
$recognizerName = $null
$microphone = $false
$startupError = $null
try {
  $installed = @([System.Speech.Recognition.SpeechRecognitionEngine]::InstalledRecognizers())
  if ($installed.Count -gt 0) {
    $ui = [System.Globalization.CultureInfo]::CurrentUICulture
    $pick = $installed | Where-Object { $_.Culture.Name -eq $ui.Name } | Select-Object -First 1
    if (-not $pick) { $pick = $installed | Where-Object { $_.Culture.TwoLetterISOLanguageName -eq $ui.TwoLetterISOLanguageName } | Select-Object -First 1 }
    if (-not $pick) { $pick = $installed[0] }
    $engine = New-Object System.Speech.Recognition.SpeechRecognitionEngine($pick)
    $recognizerName = $pick.Name
    try { $engine.SetInputToDefaultAudioDevice(); $microphone = $true } catch { $startupError = 'No microphone available: ' + $_.Exception.Message }
    Register-ObjectEvent -InputObject $engine -EventName SpeechRecognized -SourceIdentifier 'ok.recognized' | Out-Null
    Register-ObjectEvent -InputObject $engine -EventName SpeechHypothesized -SourceIdentifier 'ok.hypothesized' | Out-Null
    Register-ObjectEvent -InputObject $engine -EventName RecognizeCompleted -SourceIdentifier 'ok.completed' | Out-Null
  } else {
    $startupError = 'No speech recognizer is installed for this Windows language.'
  }
} catch {
  $engine = $null
  $startupError = 'Speech recognizer unavailable: ' + $_.Exception.Message
}

$ready = @{ event = 'ready'; recognizer = ($null -ne $engine); microphone = $microphone; voices = $voiceNames; synthesizer = ($null -ne $synth) }
if ($recognizerName) { $ready.recognizerName = $recognizerName }
Send-Event $ready
if ($startupError) { Send-Error $startupError }

# ---- recognition state machine ----
$script:running = $false      # RecognizeAsync active
$script:mode = 'idle'         # idle | wake | dictate
$script:session = $null       # 'wake' or 'dictate' (what listen() asked for)
$script:wakePhrases = @('hey overkill')
$script:pending = $null       # mode to start once the current recognition completes
$script:finals = New-Object System.Collections.Generic.List[string]
$script:WakeConfidence = 0.6

function Start-Mode([string]$m) {
  if (-not $engine) { Send-Error 'Voice input needs a Windows speech recognizer.'; return }
  if ($script:running) {
    # Switch after the running recognition finishes (RecognizeCompleted).
    $script:pending = $m
    try { $engine.RecognizeAsyncCancel() } catch { }
    return
  }
  try {
    $engine.SetInputToDefaultAudioDevice()
  } catch {
    $script:mode = 'idle'; $script:session = $null
    Send-Error ('No microphone available: ' + $_.Exception.Message)
    Send-Event @{ event = 'idle' }
    return
  }
  $engine.UnloadAllGrammars()
  if ($m -eq 'wake') {
    $choices = New-Object System.Speech.Recognition.Choices
    foreach ($p in $script:wakePhrases) { $choices.Add([string]$p) }
    $gb = New-Object System.Speech.Recognition.GrammarBuilder
    $gb.Culture = $engine.RecognizerInfo.Culture
    $gb.Append($choices)
    $g = New-Object System.Speech.Recognition.Grammar($gb)
    $g.Name = 'wake'
    $engine.LoadGrammar($g)
    $engine.InitialSilenceTimeout = [TimeSpan]::Zero
    $engine.BabbleTimeout = [TimeSpan]::Zero
    $engine.EndSilenceTimeout = [TimeSpan]::FromMilliseconds(400)
    $engine.RecognizeAsync([System.Speech.Recognition.RecognizeMode]::Multiple)
  } else {
    $g = New-Object System.Speech.Recognition.DictationGrammar
    $g.Name = 'dictate'
    $engine.LoadGrammar($g)
    $script:finals.Clear()
    $engine.InitialSilenceTimeout = [TimeSpan]::FromSeconds(8)
    $engine.BabbleTimeout = [TimeSpan]::FromSeconds(20)
    $engine.EndSilenceTimeout = [TimeSpan]::FromMilliseconds(1500)
    $engine.EndSilenceTimeoutAmbiguous = [TimeSpan]::FromMilliseconds(1500)
    # Single: the recognition (one utterance) ends after 1.5 s of silence.
    $engine.RecognizeAsync([System.Speech.Recognition.RecognizeMode]::Single)
  }
  $script:running = $true
  $script:mode = $m
  Send-Event @{ event = 'listening'; mode = $m }
}

function Stop-Listening {
  $script:session = $null
  $script:pending = $null
  if ($script:running -and $engine) {
    $script:pending = '__idle'
    try { $engine.RecognizeAsyncCancel() } catch { }
  } else {
    $script:mode = 'idle'
    Send-Event @{ event = 'idle' }
  }
}

function Finish-Utterance([bool]$timedOut) {
  $text = (($script:finals | Where-Object { $_ }) -join ' ').Trim()
  $script:finals.Clear()
  $u = @{ event = 'utterance'; text = $text }
  if ($timedOut) { $u.timeout = $true }
  Send-Event $u
}

function Handle-Command([string]$line) {
  $msg = $null
  try { $msg = $line | ConvertFrom-Json } catch { Send-Error 'Invalid JSON command.'; return }
  switch ([string]$msg.cmd) {
    'listen' {
      $m = [string]$msg.mode
      if ($m -ne 'dictate') { $m = 'wake' }
      if ($msg.wake) {
        $phrases = @(([string]$msg.wake) -split '\|' | ForEach-Object { $_.Trim().ToLowerInvariant() } | Where-Object { $_ -match '^[a-z ]{2,40}$' })
        if ($phrases.Count -gt 0) { $script:wakePhrases = $phrases }
      }
      $script:session = $m
      Start-Mode $m
    }
    'stop' { Stop-Listening }
    'speak' {
      if (-not $synth) { Send-Error 'Speech synthesis is unavailable.'; break }
      $text = [string]$msg.text
      if (-not $text.Trim()) { break }
      $rate = 0
      if ($null -ne $msg.rate) { $rate = [Math]::Max(-10, [Math]::Min(10, [int]$msg.rate)) }
      $synth.Rate = $rate
      if ($msg.voice) { try { $synth.SelectVoice([string]$msg.voice) } catch { } }
      [void]$synth.SpeakAsync($text)
    }
    'stopSpeaking' { if ($synth) { $synth.SpeakAsyncCancelAll() } }
    'voices' { Send-Event @{ event = 'voices'; voices = $voiceNames } }
    'quit' { $script:alive = $false }
    '__eof' { $script:alive = $false }
    default { Send-Error ('Unknown command: ' + [string]$msg.cmd) }
  }
}

function Handle-Event($ev) {
  $a = $ev.SourceEventArgs
  switch ($ev.SourceIdentifier) {
    'ok.recognized' {
      $r = $a.Result
      if ($script:mode -eq 'wake') {
        if ($r.Confidence -ge $script:WakeConfidence) {
          Send-Event @{ event = 'wake'; text = $r.Text; confidence = [Math]::Round([double]$r.Confidence, 3) }
          Start-Mode 'dictate'
        }
      } elseif ($script:mode -eq 'dictate') {
        if ($r.Text) {
          $script:finals.Add($r.Text)
          Send-Event @{ event = 'final'; text = $r.Text; confidence = [Math]::Round([double]$r.Confidence, 3) }
        }
      }
    }
    'ok.hypothesized' {
      if ($script:mode -eq 'dictate') { Send-Event @{ event = 'partial'; text = $a.Result.Text } }
    }
    'ok.completed' {
      $wasMode = $script:mode
      $script:running = $false
      if ($a.Error) { Send-Error ('Recognition failed: ' + $a.Error.Message) }
      $next = $script:pending
      $script:pending = $null
      if ($wasMode -eq 'dictate' -and -not $next) {
        Finish-Utterance ([bool]$a.InitialSilenceTimeout)
        if ($script:session -eq 'wake') { $next = 'wake' } else { $script:session = $null; $next = '__idle' }
      }
      if ($next -and $next -ne '__idle' -and $null -ne $script:session) {
        Start-Mode $next
      } else {
        $script:mode = 'idle'
        Send-Event @{ event = 'idle' }
      }
    }
    'ok.speakStarted' { Send-Event @{ event = 'speaking' } }
    'ok.speakCompleted' {
      $done = @{ event = 'spoken' }
      if ($a.Cancelled) { $done.cancelled = $true }
      Send-Event $done
    }
  }
}

# ---- main loop ----
$script:alive = $true
while ($script:alive) {
  $line = $null
  while ($script:alive -and $queue.TryDequeue([ref]$line)) {
    if ($line.Trim()) {
      try { Handle-Command $line | Out-Null } catch { Send-Error $_.Exception.Message }
    }
  }
  foreach ($ev in @(Get-Event -ErrorAction SilentlyContinue)) {
    try { Handle-Event $ev } catch { Send-Error $_.Exception.Message }
    Remove-Event -EventIdentifier $ev.EventIdentifier -ErrorAction SilentlyContinue
  }
  if ($script:alive) { Start-Sleep -Milliseconds 40 }
}

# ---- shutdown ----
foreach ($sub in @(Get-EventSubscriber -ErrorAction SilentlyContinue)) {
  try { Unregister-Event -SubscriptionId $sub.SubscriptionId -ErrorAction Stop } catch { }
}
try { if ($engine) { $engine.RecognizeAsyncCancel(); $engine.Dispose() } } catch { }
try { if ($synth) { $synth.SpeakAsyncCancelAll(); $synth.Dispose() } } catch { }
Send-Event @{ event = 'bye' }
[Environment]::Exit(0)
