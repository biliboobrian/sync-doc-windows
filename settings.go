//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"syncdoc/windows/internal/engine"
)

func normalizeServer(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s != "" && !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "https://" + s
	}
	return s
}

func (a *App) showSettings() {
	var (
		dlg                            *walk.Dialog
		serverLE, userLE, passLE, dirLE *walk.LineEdit
		autoCB                         *walk.CheckBox
		msgLbl, accountLbl             *walk.Label
		saveBtn, cancelBtn, logoutBtn  *walk.PushButton
	)
	loggedIn := a.cfg.Token != ""
	account := "Non connecté"
	if loggedIn {
		account = "Connecté en tant que " + a.cfg.Username
	}

	save := func() {
		msgLbl.SetText("")
		server := normalizeServer(serverLE.Text())
		user := strings.TrimSpace(userLE.Text())
		pass := passLE.Text()
		folder := strings.TrimSpace(dirLE.Text())
		if server == "" || user == "" || folder == "" {
			msgLbl.SetText("Renseignez le serveur, l'utilisateur et le dossier.")
			return
		}
		folder, _ = filepath.Abs(folder)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			msgLbl.SetText("Dossier inaccessible : " + err.Error())
			return
		}

		token := a.cfg.Token
		if token == "" || pass != "" || server != a.cfg.Server || user != a.cfg.Username {
			if pass == "" {
				msgLbl.SetText("Saisissez votre mot de passe.")
				passLE.SetFocus()
				return
			}
			saveBtn.SetEnabled(false)
			saveBtn.SetText("Connexion…")
			host, _ := os.Hostname()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			tok, err := engine.Login(ctx, server, user, pass, "Windows · "+host)
			cancel()
			saveBtn.SetEnabled(true)
			saveBtn.SetText("Enregistrer")
			if err != nil {
				msgLbl.SetText(errText(err))
				return
			}
			token = tok
		}

		if err := setAutostart(autoCB.Checked()); err != nil {
			msgLbl.SetText("Démarrage automatique : " + err.Error())
			return
		}
		a.cfg.Server, a.cfg.Username, a.cfg.Token, a.cfg.Folder = server, user, token, folder
		if err := a.cfg.save(); err != nil {
			msgLbl.SetText("Enregistrement impossible : " + err.Error())
			return
		}
		dlg.Accept()
		a.startEngine()
		_ = a.ni.ShowInfo("SyncDoc", "Synchronisation de « "+folder+" » activée.")
	}

	logout := func() {
		if walk.MsgBox(dlg, "Se déconnecter", "Arrêter la synchronisation sur ce PC ?\nVos fichiers locaux sont conservés.",
			walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != walk.DlgCmdYes {
			return
		}
		a.stopEngine()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = engine.NewClient(a.cfg.Server, a.cfg.Token).Logout(ctx)
		cancel()
		a.cfg.Token = ""
		_ = a.cfg.save()
		_ = os.Remove(stateFile())
		a.setTray(engine.NeedLogin, "Déconnecté")
		accountLbl.SetText("Non connecté")
		logoutBtn.SetVisible(false)
	}

	err := Dialog{
		AssignTo:      &dlg,
		Title:         "SyncDoc — Paramètres",
		DefaultButton: &saveBtn,
		CancelButton:  &cancelBtn,
		MinSize:       Size{Width: 480},
		Layout:        VBox{Margins: Margins{Left: 14, Top: 14, Right: 14, Bottom: 14}, Spacing: 10},
		Children: []Widget{
			Label{Text: "Synchronisez un dossier de ce PC avec votre serveur SyncDoc.", Font: Font{PointSize: 10}},
			Composite{
				Layout: Grid{Columns: 3, MarginsZero: true, Spacing: 8},
				Children: []Widget{
					Label{Text: "Serveur :"},
					LineEdit{AssignTo: &serverLE, Text: a.cfg.Server, CueBanner: "https://cloud.exemple.fr", ColumnSpan: 2},
					Label{Text: "Utilisateur :"},
					LineEdit{AssignTo: &userLE, Text: a.cfg.Username, ColumnSpan: 2},
					Label{Text: "Mot de passe :"},
					LineEdit{AssignTo: &passLE, PasswordMode: true, ColumnSpan: 2,
						CueBanner: map[bool]string{true: "(inchangé)", false: ""}[loggedIn]},
					Label{Text: "Dossier :"},
					LineEdit{AssignTo: &dirLE, Text: a.cfg.Folder},
					PushButton{Text: "Parcourir…", OnClicked: func() {
						fd := &walk.FileDialog{Title: "Dossier à synchroniser", InitialDirPath: dirLE.Text()}
						if ok, _ := fd.ShowBrowseFolder(dlg); ok {
							dirLE.SetText(fd.FilePath)
						}
					}},
				},
			},
			CheckBox{AssignTo: &autoCB, Text: "Lancer SyncDoc à l'ouverture de session Windows", Checked: autostartEnabled() || !loggedIn},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					Label{AssignTo: &accountLbl, Text: account, TextColor: walk.RGB(0x6b, 0x72, 0x80)},
					HSpacer{},
					PushButton{AssignTo: &logoutBtn, Text: "Se déconnecter", Visible: loggedIn, OnClicked: logout},
				},
			},
			Label{AssignTo: &msgLbl, TextColor: walk.RGB(0xdc, 0x26, 0x26)},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					Label{Text: "v" + version, TextColor: walk.RGB(0x9a, 0xa1, 0xad)},
					HSpacer{},
					PushButton{AssignTo: &saveBtn, Text: "Enregistrer", OnClicked: save},
					PushButton{AssignTo: &cancelBtn, Text: "Annuler", OnClicked: func() { dlg.Cancel() }},
				},
			},
		},
	}.Create(a.mw)
	if err != nil {
		walk.MsgBox(nil, "SyncDoc", err.Error(), walk.MsgBoxIconError)
		return
	}
	if a.cfg.Server == "" {
		serverLE.SetFocus()
	} else if !loggedIn {
		passLE.SetFocus()
	}
	dlg.Run()
}
