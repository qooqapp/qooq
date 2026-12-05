# The README's demo: `qooq deploy .` on a project with no qooq.yaml.
#
# Re-record with vhs (https://github.com/charmbracelet/vhs) from a copy of
# examples/flask-app named my-app, with qooq running and `qooq` on PATH:
#
#   cp -R examples/flask-app /tmp/my-app && cd /tmp/my-app
#   vhs path/to/docs/demo/deploy.tape
#
# The last few seconds of deploy.gif are a screenshot of the deployed page,
# taken with headless Chromium at the URL qooq printed and appended with
# ffmpeg; vhs records only the terminal.
#
# Remove the my-app service afterwards: qooq watch rm my-app

Output "deploy.gif"

Set Shell "bash"
Set FontSize 18
Set Width 1120
Set Height 540
Set Padding 24
Set TypingSpeed 55ms
Set Theme "Dracula"

Hide
Type "export PS1='\[\e[1;36m\]my-app\[\e[0m\] $ ' && clear"
Enter
Sleep 1s
Show

Sleep 500ms
Type "ls"
Enter
Sleep 1.5s

Type "qooq deploy ."
Sleep 400ms
Enter
Wait+Screen@240s /deployed:/
Sleep 2s

Type "qooq watch ls"
Enter
Sleep 4s
