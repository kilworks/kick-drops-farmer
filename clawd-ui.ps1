# Live screen for clawd: XP, watched channel, drop campaigns (pick priority and
# refuse campaigns with the keyboard), recent claims, log. Talks only to the
# clawd API, so it works for a local clawd or one on another machine.
#   powershell -File clawd-ui.ps1                               # local clawd, English
#   powershell -File clawd-ui.ps1 -Api http://192.168.1.10:8099 -Lang fr
param(
    [string]$Api = 'http://127.0.0.1:8099',
    [ValidateSet('en', 'fr')][string]$Lang = 'en',
    [int]$Every = 1800
)

$ErrorActionPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [Text.Encoding]::UTF8
$Host.UI.RawUI.WindowTitle = 'clawd'

$T = @{
    en = @{
        running = 'RUNNING'; down = 'CLAWD UNREACHABLE'; watching = ' Watching '; none = 'no campaign'
        noApi = " clawd API unreachable at $Api (is clawd running?)"; in = 'in'
        noAcc = ' clawd is running but no account is farming yet: login refused or expired? Re-export the cookies and run start.bat (or clawd -add).'
        campaigns = ' CAMPAIGNS'; order = '   watch order, then the rest'
        head = @('#', 'PRIO', 'STATE', 'CAMPAIGN', 'REWARD', 'PROGRESS', 'LEFT', 'ENDS')
        noCamp = '    no campaign yet (auto mode not computed, or no auto_drops account)'
        st = @{ watched = 'WATCHED'; cible = 'queued'; refusee = 'REFUSED'; terminee = 'DONE'; 'hors delai' = 'NO TIME' }
        done = 'done'; d = 'd'; h = 'h'
        keys = @('up/down', ' select   ', 'P', ' priority   ', '+ -', ' move up/down   ', 'R', ' refuse/allow   ', 'Enter', ' reload   ', 'Q', ' quit')
        claims = ' RECENT CLAIMS'; noClaims = '   none since clawd started'; got = '  claimed'; failed = '  failed'
        log = ' LOG'; foot = ' Data reloaded every {0} min (last: {1}), local time'
        sendFail = 'Could not reach clawd: {0}'; recalc = '{0}, recomputing...'
        applied = '{0}. The watched channel follows at clawd''s next check (5 min at most).'
        isDone = 'Campaign done, nothing to prioritise.'; needPrio = 'Not a priority: press P first.'
        unprio = '{0} is no longer a priority'; prio = '{0} is now priority {1}'
        up = '{0} moved up to {1}'; downTo = '{0} moved down to {1}'
        allowed = '{0} allowed again'; refused = '{0} refused'
    }
    fr = @{
        running = 'EN MARCHE'; down = 'CLAWD INJOIGNABLE'; watching = ' Regarde '; none = 'aucune campagne'
        noApi = " API de clawd injoignable sur $Api (clawd tourne-t-il ?)"; in = 'dans'
        noAcc = ' clawd tourne mais aucun compte ne farme encore : login refuse ou expire ? Refaire l''export des cookies puis start.bat (ou clawd -add).'
        campaigns = ' CAMPAGNES'; order = '   ordre de visionnage, puis le reste'
        head = @('#', 'PRIO', 'ETAT', 'CAMPAGNE', 'RECOMPENSE', 'PROGRESSION', 'RESTE', 'FIN')
        noCamp = '    aucune campagne (mode auto pas encore calcule, ou aucun compte auto_drops)'
        st = @{ watched = 'REGARDEE'; cible = 'en attente'; refusee = 'REFUSEE'; terminee = 'TERMINEE'; 'hors delai' = 'HORS DELAI' }
        done = 'fini'; d = 'j'; h = 'h'
        keys = @('haut/bas', ' choisir   ', 'P', ' priorite   ', '+ -', ' monter/descendre   ', 'R', ' refuser/autoriser   ', 'Entree', ' rafraichir   ', 'Q', ' quitter')
        claims = ' DERNIERS CLAIMS'; noClaims = '   aucun depuis le demarrage de clawd'; got = '  recupere'; failed = '  echec'
        log = ' JOURNAL'; foot = ' Donnees relues toutes les {0} min (derniere : {1}), heures locales'
        sendFail = 'Echec de l''envoi a clawd : {0}'; recalc = '{0}, recalcul...'
        applied = '{0}. La chaine regardee suit au prochain controle de clawd (5 min au plus).'
        isDone = 'Campagne terminee, rien a prioriser.'; needPrio = 'Pas prioritaire : P d''abord.'
        unprio = '{0} n''est plus prioritaire'; prio = '{0} prioritaire (rang {1})'
        up = '{0} monte au rang {1}'; downTo = '{0} descend au rang {1}'
        allowed = '{0} de nouveau autorisee'; refused = '{0} refusee'
    }
}[$Lang]

$script:data = $null; $script:acc = $null; $script:sel = 0
$script:msg = ''; $script:msgCol = 'Gray'; $script:fetchedAt = $null

function Fetch {
    $script:data = Invoke-RestMethod -Uri "$Api/api" -TimeoutSec 6
    $script:acc = if ($script:data) { $script:data.accounts | Where-Object { -not $_.disabled } | Select-Object -First 1 } else { $null }
    $script:fetchedAt = Get-Date
}

function Campaigns { if ($script:acc -and $script:acc.campaigns) { @($script:acc.campaigns) } else { @() } }

# clawd logs "YYYY/MM/DD HH:MM:SS" in its own local time; shown as is, minus the date.
function Log-Parts([string]$line) {
    if ($line -match '^\d{4}/\d\d/\d\d (\d\d:\d\d:\d\d) (.*)$') { return @($Matches[1], ($Matches[2] -replace '^\[[^\]]+\] ', '')) }
    @('        ', $line)
}

# Progress bar drawn with background colour: readable whatever the console font.
function Bar([double]$ratio, [int]$width, [string]$col = 'Green') {
    $ratio = [Math]::Max(0.0, [Math]::Min(1.0, $ratio))  # integer 0/1 would pick the int overload and round everything
    $n = [int][Math]::Round($ratio * $width)
    @((' ' * $n), "bg:$col", (' ' * ($width - $n)), 'bg:DarkGray')
}

# Writes a line of (text, colour) segments. Colour: 'Cyan' (text), 'bg:Green'
# (background), 'White/DarkBlue' (text/background). Padded to the edge so it
# erases the previous frame.
function Out-Line([object[]]$segs) {
    $segs = @($segs | ForEach-Object { $_ })
    $w = [Console]::WindowWidth - 1; $used = 0
    for ($i = 0; $i -lt $segs.Count; $i += 2) {
        $txt = [string]$segs[$i]; $col = [string]$segs[$i + 1]
        if ($used + $txt.Length -gt $w) { $txt = $txt.Substring(0, [Math]::Max(0, $w - $used)) }
        if ($col -like 'bg:*') { Write-Host $txt -NoNewline -BackgroundColor $col.Substring(3) }
        elseif ($col -like '*/*') { $fg, $bg = $col -split '/'; Write-Host $txt -NoNewline -ForegroundColor $fg -BackgroundColor $bg }
        else { Write-Host $txt -NoNewline -ForegroundColor $col }
        $used += $txt.Length
    }
    Write-Host (' ' * [Math]::Max(0, $w - $used))
}

function Fit([string]$s, [int]$n) { if ($s.Length -gt $n) { $s.Substring(0, $n - 1) + '.' } else { $s.PadRight($n) } }

function Time-Left($ends) {
    $d = ([datetime]$ends).ToUniversalTime() - (Get-Date).ToUniversalTime()
    if ($d.TotalDays -ge 1) { '{0} {1}' -f [int][Math]::Floor($d.TotalDays), $T.d } else { '{0} {1}' -f [int][Math]::Floor($d.TotalHours), $T.h }
}

# Sends priority and refused lists to clawd, then reloads once clawd has recomputed.
function Send-Prefs([string[]]$prio, [string[]]$excl, [string]$what) {
    $body = @{ account = $script:acc.name; priority = @($prio); exclude = @($excl) } | ConvertTo-Json -Compress
    try {
        Invoke-RestMethod -Uri "$Api/api/prefs" -Method Post -ContentType 'application/json; charset=utf-8' `
            -Body ([Text.Encoding]::UTF8.GetBytes($body)) -TimeoutSec 6 -ErrorAction Stop | Out-Null
    } catch {
        $script:msg = $T.sendFail -f $_.Exception.Message; $script:msgCol = 'Red'; return
    }
    $script:msg = $T.recalc -f $what; $script:msgCol = 'Yellow'; Draw
    Start-Sleep 4; Fetch
    $script:msg = $T.applied -f $what; $script:msgCol = 'Green'
}

function Change([string]$action) {
    $rows = Campaigns
    if (-not $rows.Count) { return }
    $c = $rows[$script:sel]
    $prio = [System.Collections.ArrayList]@($rows | Where-Object { $_.priority -ge 0 } | Sort-Object priority | ForEach-Object { $_.name })
    $excl = [System.Collections.ArrayList]@($rows | Where-Object { $_.state -eq 'refusee' } | ForEach-Object { $_.name })
    $i = $prio.IndexOf($c.name)
    switch ($action) {
        'prio' {
            if ($c.state -eq 'terminee') { $script:msg = $T.isDone; $script:msgCol = 'Yellow'; return }
            if ($i -ge 0) { $prio.RemoveAt($i); $what = $T.unprio -f $c.name }
            else { [void]$prio.Add($c.name); $excl.Remove($c.name); $what = $T.prio -f $c.name, $prio.Count }
        }
        'up' {
            if ($i -lt 0) { $script:msg = $T.needPrio; $script:msgCol = 'Yellow'; return }
            if ($i -eq 0) { return }
            $prio.RemoveAt($i); $prio.Insert($i - 1, $c.name); $what = $T.up -f $c.name, $i
        }
        'down' {
            if ($i -lt 0) { $script:msg = $T.needPrio; $script:msgCol = 'Yellow'; return }
            if ($i -ge $prio.Count - 1) { return }
            $prio.RemoveAt($i); $prio.Insert($i + 1, $c.name); $what = $T.downTo -f $c.name, ($i + 2)
        }
        'refuse' {
            if ($excl.Contains($c.name)) { $excl.Remove($c.name); $what = $T.allowed -f $c.name }
            else { [void]$excl.Add($c.name); if ($i -ge 0) { $prio.RemoveAt($i) }; $what = $T.refused -f $c.name }
        }
    }
    Send-Prefs $prio $excl $what
    # Keep the selection on the same campaign after the new sort.
    $rows = Campaigns
    for ($k = 0; $k -lt $rows.Count; $k++) { if ($rows[$k].name -eq $c.name) { $script:sel = $k } }
}

function Draw {
    $w = [Console]::WindowWidth - 1
    [Console]::SetCursorPosition(0, 0)
    $a = $script:acc

    # -- header
    $state = if ($script:data) { @($T.running, 'Green') } else { @($T.down, 'Red') }
    Out-Line @(' CLAWD', 'Cyan', ' -', 'Gray', " $Api   ", 'Cyan', ((Get-Date -Format 'HH:mm:ss') + '   '), 'Gray', $state[0], $state[1])
    Out-Line @(('-' * $w), 'Gray')

    # -- account and XP
    if ($a) {
        $tot = $a.progress_xp + $a.to_next
        $pct = if ($tot) { $a.progress_xp / $tot } else { 0 }
        Out-Line (@((' ' + $a.name), 'White', "  L$($a.level)  ", 'Cyan') + (Bar $pct 24) + @(
                  ('  {0:P0}  {1}/{2} XP' -f $pct, $a.progress_xp, $tot), 'Gray',
                  "   $($a.xp_per_hour) XP/h", 'Yellow', "   L$($a.level + 1) $($T.in) $($a.eta_next_level)", 'Gray'))
        $camp = if ($a.target) { $a.target } else { $T.none }
        Out-Line @($T.watching, 'Gray', $(if ($a.channel) { $a.channel } else { '-' }), 'Cyan', '  ->  ', 'Gray', $camp, 'White')
    } else {
        Out-Line @($(if ($script:data) { $T.noAcc } else { $T.noApi }), 'Yellow')
        Out-Line @('', 'Gray')
    }
    Out-Line @('', 'Gray')

    # -- campaigns
    $rows = Campaigns
    $nw = [Math]::Max(12, [Math]::Min(28, [int](($w - 78) / 2)))
    $hd = $T.head
    Out-Line @($T.campaigns, 'White', $T.order, 'Gray')
    Out-Line @(('    {0}  {1}  {2} {3} {4} {5}  {6} {7}' -f $hd[0], (Fit $hd[1] 4), (Fit $hd[2] 10), (Fit $hd[3] $nw), (Fit $hd[4] $nw), (Fit $hd[5] 26), (Fit $hd[6] 9), $hd[7]), 'Gray')
    if (-not $rows.Count) { Out-Line @($T.noCamp, 'Gray') }
    if ($script:sel -ge $rows.Count) { $script:sel = [Math]::Max(0, $rows.Count - 1) }
    for ($i = 0; $i -lt $rows.Count; $i++) {
        $c = $rows[$i]; $isSel = $i -eq $script:sel
        $watched = $a -and $c.name -eq $a.target -and $c.state -eq 'cible'
        $label = if ($watched) { $T.st.watched } else { $T.st[$c.state] }
        if (-not $label) { $label = $c.state }
        $ecol = switch ($c.state) { 'cible' { if ($watched) { 'Green' } else { 'Gray' } } 'refusee' { 'Red' } 'hors delai' { 'Yellow' } default { 'Gray' } }
        $num = if ($c.rank -ge 0) { '{0,2}' -f ($c.rank + 1) } else { ' -' }
        $pr = if ($c.priority -ge 0) { 'P{0}' -f ($c.priority + 1) } else { '' }
        $nameCol = if ($isSel) { 'White/DarkBlue' } elseif ($watched) { 'Green' } elseif ($c.state -eq 'cible') { 'White' } else { 'Gray' }
        $ratio = if ($c.required) { $c.units / $c.required } else { 0 }
        $barCol = if ($watched) { 'Green' } elseif ($c.state -eq 'cible') { 'DarkCyan' } elseif ($c.state -eq 'terminee') { 'DarkGreen' } else { 'Gray' }
        $left = if ($c.state -eq 'terminee') { $T.done } else { '{0} min' -f $c.left }
        Out-Line (@($(if ($isSel) { ' > ' } else { '   ' }), 'Yellow', ($num + '  '), 'Gray', (Fit $pr 6), 'Yellow',
                    (Fit $label 11), $ecol, (Fit $c.name $nw), $nameCol, (' ' + (Fit $c.reward $nw) + ' '), 'Gray') +
                  (Bar $ratio 14 $barCol) + @((' {0,5}/{1,-5}' -f $c.units, $c.required), 'Gray',
                    ('  ' + (Fit $left 9)), 'Gray', (' ' + (Time-Left $c.ends_at)), 'Gray'))
    }
    $k = $T.keys
    Out-Line @(' ', 'Gray', $k[0], 'Cyan', $k[1], 'Gray', $k[2], 'Cyan', $k[3], 'Gray', $k[4], 'Cyan', $k[5], 'Gray',
               $k[6], 'Cyan', $k[7], 'Gray', $k[8], 'Cyan', $k[9], 'Gray', $k[10], 'Cyan', $k[11], 'Gray')
    Out-Line @((' ' + $script:msg), $script:msgCol)

    # -- claims
    Out-Line @($T.claims, 'White')
    $cl = if ($a -and $a.claims) { @($a.claims) | Select-Object -Last 4 } else { @() }
    if (-not $cl) { Out-Line @($T.noClaims, 'Gray') }
    foreach ($x in $cl) {
        Out-Line @(('   ' + ([datetime]$x.at).ToLocalTime().ToString('dd/MM HH:mm') + '  '), 'Gray', $x.reward, 'White',
                   $(if ($x.ok) { $T.got } else { $T.failed }), $(if ($x.ok) { 'Green' } else { 'Red' }))
    }
    Out-Line @('', 'Gray')

    # -- log: takes the space left, so the header never scrolls off
    Out-Line @($T.log, 'White')
    $room = [Math]::Max(1, [Console]::WindowHeight - [Console]::CursorTop - 3)
    if ($script:data -and $script:data.log) {
        foreach ($l in (@($script:data.log) | Select-Object -Last $room)) {
            $t, $m = Log-Parts $l
            $col = switch -Regex ($m) {
                # break : premiere regle qui colle, sinon une ligne a deux couleurs.
                'CLAIM'                                     { 'Green'; break }
                'HTTP [45]\d\d|impossible|illisible|erreur' { 'Red'; break }
                'drops auto:'                               { 'Yellow'; break }
                'watch:'                                    { 'Cyan'; break }
                'drops:'                                    { 'White'; break }
                default                                     { 'Gray' }
            }
            Out-Line @(('   ' + $t + '  '), 'Gray', $m, $col)
        }
    }
    Out-Line @(('-' * $w), 'Gray')
    $last = if ($script:fetchedAt) { $script:fetchedAt.ToString('HH:mm') } else { '-' }
    Out-Line @(($T.foot -f [int]($Every / 60), $last), 'Gray')
    for ($y = [Console]::CursorTop; $y -lt [Console]::WindowHeight - 1; $y++) { Out-Line @('', 'Gray') }
}

[Console]::CursorVisible = $false
Clear-Host
try {
    $lastW = [Console]::WindowWidth
    :main while ($true) {
        Fetch
        $until = (Get-Date).AddSeconds($Every)
        Draw
        while ((Get-Date) -lt $until) {
            if ([Console]::WindowWidth -ne $lastW) { Clear-Host; $lastW = [Console]::WindowWidth; Draw }
            if (-not [Console]::KeyAvailable) { Start-Sleep -Milliseconds 150; continue }
            $k = [Console]::ReadKey($true)
            $n = (Campaigns).Count
            # Arrows and Enter by key, the rest by typed character: '-' sits on
            # the 6 key on AZERTY keyboards.
            if ($k.Key -eq 'UpArrow') { if ($script:sel -gt 0) { $script:sel-- } }
            elseif ($k.Key -eq 'DownArrow') { if ($script:sel -lt $n - 1) { $script:sel++ } }
            elseif ($k.Key -eq 'Enter') { $script:msg = ''; continue main }
            else {
                switch ([string]$k.KeyChar) {
                    '+' { Change 'up' }
                    '-' { Change 'down' }
                    'p' { Change 'prio' }
                    'r' { Change 'refuse' }
                    'q' { break main }
                }
            }
            Draw
        }
    }
} finally {
    [Console]::CursorVisible = $true
    Clear-Host
}
