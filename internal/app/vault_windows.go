package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/motivated2die/flit/internal/config"
	"github.com/motivated2die/flit/internal/detect"
	"github.com/motivated2die/flit/internal/install"
	"github.com/motivated2die/flit/internal/logx"
	"github.com/motivated2die/flit/internal/session"
	"github.com/motivated2die/flit/internal/ui"
	"github.com/motivated2die/flit/internal/vault"
)

const pageUnlock = "unlock"

// vaultState tracks whether flit's encrypted vault is unlocked or awaiting setup/recovery.
// Zero value is vaultUnlocked so existing test fixtures remain unlocked by default.
type vaultState uint8

const (
	vaultUnlocked vaultState = iota
	vaultSetupNew
	vaultSetupUpgrade
	vaultLocked
	vaultMissingData
)

func (a *App) vaultReady() bool {
	return a.vaultState == vaultUnlocked
}

func (a *App) ownerHwnd() uintptr {
	if a.win != nil {
		if h := a.win.Hwnd(); h != 0 {
			return h
		}
	}
	if a.tray != nil {
		return a.tray.Hwnd()
	}
	return 0
}

// initVault inspects dataDir on startup and sets initial vaultState and page.
func (a *App) initVault() {
	v, err := vault.Open(a.dataDir)
	switch {
	case err == nil:
		a.vault = v
		a.vaultState = vaultUnlocked
	case errors.Is(err, vault.ErrVaultNotFound):
		if !a.cfg.SetupComplete {
			a.vaultState = vaultSetupNew
			a.welcomeStep = 0
		} else {
			a.vaultState = vaultSetupUpgrade
			a.welcomeStep = 1
		}
		a.page = pageWelcome
	case errors.Is(err, vault.ErrVaultMissingWithData):
		a.vaultState = vaultMissingData
		a.page = pageUnlock
	default:
		if !errors.Is(err, vault.ErrVaultLocked) {
			logx.Printf("vault open: %v", err)
		}
		a.vaultState = vaultLocked
		a.page = pageUnlock
	}
}

// onVaultReady registers the unlocked vault, migrates any legacy plaintext files
// or secrets, and starts background services that touch user data.
func (a *App) onVaultReady() {
	if a.vault != nil {
		if a.vaultUnreg != nil {
			a.vaultUnreg()
		}
		a.vaultUnreg = vault.RegisterDir(a.dataDir, a.vault)
	}
	if err := config.LoadSecrets(a.dataDir, &a.cfg); err != nil {
		logx.Printf("loading encrypted secrets: %v", err)
	} else if a.vault != nil {
		// Persist splits any legacy plaintext secrets into encrypted secrets.json.
		a.save()
	}

	a.loadPeople()
	if a.cal == nil && a.tray != nil {
		a.startCalendar()
	}
	if !a.vaultReadyDone {
		a.vaultReadyDone = true
		for _, s := range session.Recover(a.dataDir) {
			logx.Printf("session %s: picked up again (%s)", s.Meta.ID, s.Meta.State)
			if a.jobs != nil {
				a.jobs.add(s)
			}
		}
		if a.watcher == nil && a.tray != nil {
			a.watcher = detect.Watch(2500*time.Millisecond, a.providerEnabled,
				func(ev detect.Event) { a.tray.Post(func() { a.onMeeting(ev) }) },
				func(err error) { logx.Printf("detection: %v", err) })
		}
	}
	a.reloadSessions()
	a.refresh()

	if a.vault != nil {
		a.startVaultMigration()
	}
}

func (a *App) startVaultMigration() {
	v := a.vault
	dataDir := a.dataDir
	skip := map[string]bool{}
	if a.rec != nil && a.rec.sess != nil {
		skip[a.rec.sess.Meta.ID] = true
	}
	done := make(chan struct{})
	a.migrateDone = done
	go func() {
		defer close(done)
		n, err := vault.MigrateDir(dataDir, v, skip)
		if err != nil {
			logx.Printf("vault migration: %v", err)
		} else if n > 0 {
			logx.Printf("vault migration: encrypted %d existing file(s)", n)
		}
		if n > 0 && a.tray != nil {
			a.tray.Post(func() {
				a.reloadSessions()
				a.invalidate()
			})
		}
	}()
}

func (a *App) ensurePendingVault() bool {
	if a.pendingVault != nil {
		return true
	}
	p, err := vault.PrepareNew()
	if err != nil {
		a.setupErr = err.Error()
		return false
	}
	a.pendingVault = p
	a.setupKeySaved = false
	a.setupKeyCopiedAt = time.Time{}
	a.setupKeySavedPath = ""
	a.setupErr = ""
	return true
}

func (a *App) finishVaultSetup() {
	if !a.ensurePendingVault() {
		a.invalidate()
		return
	}
	v, err := a.pendingVault.Commit(a.dataDir)
	if err != nil {
		a.setupErr = "Couldn't initialize encrypted storage: " + err.Error()
		a.invalidate()
		return
	}
	a.pendingVault = nil
	a.vault = v
	a.vaultState = vaultUnlocked
	a.cfg.SetupComplete = true
	a.setupErr = ""
	a.onVaultReady()
	a.go_(pageHome)
}

func (a *App) copySetupKey() {
	if !a.ensurePendingVault() {
		a.invalidate()
		return
	}
	if a.tray != nil {
		if err := ui.SetClipboard(a.ownerHwnd(), a.pendingVault.Code()); err != nil {
			a.setupErr = err.Error()
			a.invalidate()
			return
		}
	}
	a.setupKeyCopiedAt = time.Now()
	a.setupKeySaved = true
	a.setupErr = ""
	a.invalidate()
	if a.tray != nil {
		time.AfterFunc(2*time.Second, func() { a.tray.Post(a.invalidate) })
	}
}

func (a *App) saveSetupKeyToFile() {
	if a.dialogBusy || !a.ensurePendingVault() {
		return
	}
	code := a.pendingVault.Code()
	created := a.pendingVault.Created()
	owner := a.ownerHwnd()
	a.dialogBusy = true
	a.invalidate()
	go func() {
		path, ok, err := ui.SaveFileDialog(owner, "Save flit recovery key", "flit-recovery-key.txt", "txt", "Text files (*.txt)", "*.txt")
		if err == nil && ok {
			err = os.WriteFile(path, []byte(vault.FormatRecoveryFile(code, created)), 0o600)
		}
		a.tray.Post(func() {
			a.dialogBusy = false
			if err != nil {
				a.setupErr = err.Error()
			} else if ok {
				a.setupKeySavedPath = path
				a.setupKeySaved = true
				a.setupErr = ""
			}
			a.invalidate()
		})
	}()
}

func (a *App) chooseImportArchive() {
	if a.dialogBusy || a.importBusy {
		return
	}
	owner := a.ownerHwnd()
	a.dialogBusy = true
	a.invalidate()
	go func() {
		path, ok, err := ui.OpenFileDialog(owner, "Select flit encrypted archive", "flit archives (*.zip)", "*.zip")
		var info vault.ArchiveInfo
		if err == nil && ok {
			info, err = vault.InspectArchive(path)
		}
		a.tray.Post(func() {
			a.dialogBusy = false
			if err != nil {
				a.importErr = err.Error()
				a.setupErr = err.Error()
				a.unlockErr = err.Error()
			} else if ok {
				a.importZipPath = path
				a.importInfo = info
				a.importCode = ""
				a.importErr = ""
				a.setupErr = ""
				a.unlockErr = ""
				a.welcomeStep = 2
				a.page = pageWelcome
			}
			a.invalidate()
		})
	}()
}

func (a *App) runImportArchive() {
	if a.importBusy || a.importZipPath == "" {
		return
	}
	code := strings.TrimSpace(a.importCode)
	if code == "" {
		a.importErr = "Enter the recovery key for this archive."
		a.invalidate()
		return
	}
	zipPath := a.importZipPath
	dataDir := a.dataDir
	a.importBusy = true
	a.importErr = ""
	a.invalidate()

	go func() {
		v, err := vault.ImportArchive(zipPath, code, dataDir)
		a.tray.Post(func() {
			a.importBusy = false
			if err != nil {
				a.importErr = friendlyVaultError(err)
				a.invalidate()
				return
			}
			if a.pendingVault != nil {
				a.pendingVault.Discard()
				a.pendingVault = nil
			}
			if a.vault != nil {
				if a.vaultUnreg != nil {
					a.vaultUnreg()
					a.vaultUnreg = nil
				}
				a.vault.Close()
			}
			a.vault = v
			a.vaultState = vaultUnlocked
			a.importCode = ""
			a.importZipPath = ""
			a.importErr = ""

			// Register before reloading config so config.Load reads secrets.json cleanly.
			a.vaultUnreg = vault.RegisterDir(a.dataDir, a.vault)
			if cfg, lerr := config.Load(a.dataDir); lerr == nil {
				a.cfg = cfg
			} else {
				logx.Printf("config after import: %v", lerr)
			}
			a.cfg.SetupComplete = true
			ui.SetTheme(a.cfg.LightTheme)
			a.syncProviders()
			a.onVaultReady()
			a.go_(pageHome)
		})
	}()
}

func (a *App) runUnlockWithRecovery() {
	code := strings.TrimSpace(a.unlockCode)
	if code == "" {
		a.unlockErr = "Enter your recovery key."
		a.invalidate()
		return
	}
	v, err := vault.UnlockWithRecovery(a.dataDir, code)
	if err != nil {
		a.unlockErr = friendlyVaultError(err)
		a.invalidate()
		return
	}
	a.vault = v
	a.vaultState = vaultUnlocked
	a.unlockCode = ""
	a.unlockErr = ""
	a.onVaultReady()
	a.go_(pageHome)
}

func (a *App) runExportArchive() {
	if a.dialogBusy || a.exportBusy || a.vault == nil || a.rec != nil {
		return
	}
	owner := a.ownerHwnd()
	defaultName := "flit-backup-" + time.Now().Format("2006-01-02") + ".zip"
	a.dialogBusy = true
	a.exportErr = ""
	a.exportMsg = ""
	a.invalidate()

	go func() {
		zipPath, ok, err := ui.SaveFileDialog(owner, "Export encrypted archive", defaultName, "zip", "Encrypted archive (*.zip)", "*.zip")
		a.tray.Post(func() {
			a.dialogBusy = false
			if err != nil {
				a.exportErr = err.Error()
				a.invalidate()
				return
			}
			if !ok {
				a.invalidate()
				return
			}
			a.exportBusy = true
			a.exportMsg = "Exporting encrypted archive…"
			a.invalidate()
			v := a.vault
			dataDir := a.dataDir
			go func() {
				eerr := vault.ExportArchive(dataDir, zipPath, Version, v)
				a.tray.Post(func() {
					a.exportBusy = false
					if eerr != nil {
						a.exportMsg = ""
						a.exportErr = eerr.Error()
					} else {
						a.exportErr = ""
						a.exportMsg = "Saved " + shortenPath(zipPath)
					}
					a.invalidate()
				})
			}()
		})
	}()
}

func (a *App) openRotateRecoveryModal() {
	if a.vault == nil {
		return
	}
	if a.pendingRotation != nil {
		a.pendingRotation.Discard()
		a.pendingRotation = nil
	}
	r, err := a.vault.PrepareRotateRecovery()
	if err != nil {
		a.exportErr = err.Error()
		a.invalidate()
		return
	}
	a.pendingRotation = r
	a.rotateSaved = false
	a.rotateCopiedAt = time.Time{}
	a.rotateErr = ""
	a.rotateModal = true
	a.invalidate()
}

func (a *App) closeRotateModal() {
	a.rotateModal = false
	a.rotateErr = ""
	if a.pendingRotation != nil {
		a.pendingRotation.Discard()
		a.pendingRotation = nil
	}
	a.invalidate()
}

func (a *App) copyRotateKey() {
	if a.pendingRotation == nil {
		return
	}
	if a.tray != nil {
		if err := ui.SetClipboard(a.ownerHwnd(), a.pendingRotation.Code()); err != nil {
			a.rotateErr = err.Error()
			a.invalidate()
			return
		}
	}
	a.rotateCopiedAt = time.Now()
	a.rotateSaved = true
	a.rotateErr = ""
	a.invalidate()
	if a.tray != nil {
		time.AfterFunc(2*time.Second, func() { a.tray.Post(a.invalidate) })
	}
}

func (a *App) saveRotateKeyToFile() {
	if a.dialogBusy || a.pendingRotation == nil {
		return
	}
	code := a.pendingRotation.Code()
	created := a.pendingRotation.Created()
	owner := a.ownerHwnd()
	a.dialogBusy = true
	a.invalidate()
	go func() {
		path, ok, err := ui.SaveFileDialog(owner, "Save new recovery key", "flit-recovery-key.txt", "txt", "Text files (*.txt)", "*.txt")
		if err == nil && ok {
			err = os.WriteFile(path, []byte(vault.FormatRecoveryFile(code, created)), 0o600)
		}
		a.tray.Post(func() {
			a.dialogBusy = false
			if err != nil {
				a.rotateErr = err.Error()
			} else if ok {
				a.rotateSaved = true
				a.rotateErr = ""
			}
			a.invalidate()
		})
	}()
}

func (a *App) commitRotateRecovery() {
	if a.vault == nil || a.pendingRotation == nil {
		return
	}
	if err := a.vault.CommitRotateRecovery(a.dataDir, a.pendingRotation); err != nil {
		a.rotateErr = err.Error()
		a.invalidate()
		return
	}
	a.pendingRotation = nil
	a.rotateModal = false
	a.rotateErr = ""
	a.exportErr = ""
	a.exportMsg = "Recovery key updated."
	a.invalidate()
}

func friendlyVaultError(err error) string {
	switch {
	case errors.Is(err, vault.ErrInvalidRecoveryFormat):
		return "That doesn't look like a valid FLIT- recovery key. Check all 7 groups of 4 characters."
	case errors.Is(err, vault.ErrRecoveryChecksum):
		return "Recovery key checksum mismatch — check for a mistyped character."
	case errors.Is(err, vault.ErrWrongRecoveryKey):
		return "That recovery key doesn't match this encrypted data."
	case errors.Is(err, vault.ErrInvalidArchive):
		return "The selected file is not a valid flit encrypted archive."
	case errors.Is(err, vault.ErrCorruptFile):
		return "The archive or recovery key is corrupt or tampered."
	default:
		return err.Error()
	}
}

// --- Welcome / Onboarding UI ----------------------------------------------

func (a *App) welcomePage() ui.Node {
	switch a.welcomeStep {
	case 1:
		return a.welcomeRecoveryStep()
	case 2:
		return a.welcomeImportStep()
	default:
		return a.welcomeIntroStep()
	}
}

func (a *App) welcomeIntroStep() ui.Node {
	items := []ui.Node{
		ui.Title("Welcome to flit"),
		ui.Para{Text: "flit waits in the tray. When a meeting app starts using your microphone, it offers to record the meeting, then transcribes your voice and the others' separately, on this PC. All meetings, notes and summaries stay encrypted on this computer.", Muted: true},
		ui.Space(4),
		ui.Card{Gap: 2, Items: []ui.Node{
			ui.SettingRow{Label: "What's your name?", Detail: "Helps flit transcribe your name and spot your tasks", Control: a.nameFields("welcome:name")},
			ui.Divider{},
			ui.SettingRow{Label: "Your meetings are mostly in", Control: a.languageControl("welcome:lang")},
			ui.Divider{},
			ui.Toggle{ID: "welcome:autostart", Label: "Start with Windows", Detail: "Recommended: flit can only notice meetings while it runs", On: install.AutoStartEnabled(), OnChange: func(on bool) {
				_ = install.SetAutoStart(on)
				a.invalidate()
			}},
			ui.Divider{},
			a.welcomeGPURow(),
		}},
		ui.Space(4),
		ui.Caption("Speech models"),
		ui.Para{Text: "Downloaded once, all at the same time, and kept on this PC. You can finish setting up meanwhile.", Muted: true, Small: true},
		ui.Group(a.modelCards(false)),
	}
	if a.setupErr != "" {
		items = append(items, ui.Para{Text: a.setupErr, Small: true})
	}
	items = append(items,
		ui.Space(4),
		ui.HStack{Gap: 12, Items: []ui.Node{
			ui.Link{ID: "welcome:import", Glyph: ui.GlyphFolder, Label: "Import from archive…", OnClick: a.chooseImportArchive},
			ui.Group(nil),
			ui.Button{ID: "welcome:next", Label: "Continue", Glyph: ui.GlyphCheck, Primary: true, Disabled: a.dialogBusy, OnClick: func() {
				if a.ensurePendingVault() {
					a.welcomeStep = 1
				}
				a.invalidate()
			}},
		}},
	)
	return ui.VStack{Gap: 12, Items: items}
}

func (a *App) welcomeRecoveryStep() ui.Node {
	a.ensurePendingVault()
	code := ""
	if a.pendingVault != nil {
		code = a.pendingVault.Code()
	}

	title := "Save your recovery key"
	intro := "Your recordings, transcripts, notes, summaries and voiceprints are encrypted on this PC. Save this recovery key somewhere safe — you need it to import a backup on another PC or recover your meetings after a Windows reset."
	finishLabel := "Finish setup"
	if a.vaultState == vaultSetupUpgrade {
		title = "Encryption is ready"
		intro = "flit now encrypts all meetings, transcripts, notes, summaries and voiceprints at rest. Save this recovery key somewhere safe before continuing — existing files will be encrypted in the background."
		finishLabel = "Encrypt & continue"
	}

	copyLabel := "Copy"
	copyGlyph := ui.GlyphCopy
	if !a.setupKeyCopiedAt.IsZero() && time.Since(a.setupKeyCopiedAt) < 2*time.Second {
		copyLabel = "Copied"
		copyGlyph = ui.GlyphCheck
	}

	toggleDetail := "Required before continuing — flit cannot recover your key if it is lost"
	if a.setupKeySavedPath != "" {
		toggleDetail = "Saved to " + shortenPath(a.setupKeySavedPath)
	}

	items := []ui.Node{
		ui.Title(title),
		ui.Para{Text: intro, Muted: true},
		ui.Space(4),
		ui.Card{Gap: 12, Items: []ui.Node{
			ui.Caption("Your personal recovery key"),
			ui.Label{Text: code, Mono: true, Large: true},
			ui.HStack{Gap: 8, Items: []ui.Node{
				ui.Button{ID: "welcome:copykey", Label: copyLabel, Glyph: copyGlyph, OnClick: a.copySetupKey},
				ui.Button{ID: "welcome:savekey", Label: "Save to file…", Glyph: ui.GlyphDocument, Disabled: a.dialogBusy, OnClick: a.saveSetupKeyToFile},
			}},
			ui.Divider{},
			ui.Toggle{ID: "welcome:keysaved", Label: "I have saved my recovery key somewhere safe", Detail: toggleDetail, On: a.setupKeySaved, OnChange: func(on bool) {
				a.setupKeySaved = on
				a.invalidate()
			}},
		}},
	}
	if a.setupErr != "" {
		items = append(items, ui.Para{Text: a.setupErr, Small: true})
	}

	var backNode ui.Node
	if a.vaultState == vaultSetupNew {
		backNode = ui.Button{ID: "welcome:back", Label: "Back", Glyph: ui.GlyphBack, OnClick: func() {
			a.welcomeStep = 0
			a.setupErr = ""
			a.invalidate()
		}}
	}
	var rightItems []ui.Node
	if backNode != nil {
		rightItems = append(rightItems, backNode)
	}
	rightItems = append(rightItems,
		ui.Group(nil),
		ui.Button{ID: "welcome:done", Label: finishLabel, Glyph: ui.GlyphCheck, Primary: true, Disabled: !a.setupKeySaved, OnClick: a.finishVaultSetup},
	)
	items = append(items, ui.Space(4), ui.HStack{Gap: 12, Items: rightItems})
	return ui.VStack{Gap: 12, Items: items}
}

func (a *App) welcomeImportStep() ui.Node {
	fileLabel := filepath.Base(a.importZipPath)
	metaDetail := fmt.Sprintf("%d %s · backed up %s",
		a.importInfo.Manifest.Sessions,
		plural(a.importInfo.Manifest.Sessions, "meeting"),
		a.importInfo.Manifest.Created.Local().Format("2 Jan 2006 15:04"),
	)
	goLabel := "Import"
	if a.importBusy {
		goLabel = "Importing…"
	}

	items := []ui.Node{
		ui.Title("Import from archive"),
		ui.Para{Text: "Restore your encrypted meetings, notes, summaries, voiceprints and settings from an exported flit archive.", Muted: true},
		ui.Space(4),
		ui.Card{Gap: 10, Items: []ui.Node{
			ui.SettingRow{Label: fileLabel, Detail: metaDetail, Control: ui.Button{ID: "import:pick", Label: "Change file…", Disabled: a.dialogBusy || a.importBusy, OnClick: a.chooseImportArchive}},
			ui.Divider{},
			ui.SettingRow{
				Label:  "Recovery key",
				Detail: "Enter the FLIT-... key created with this backup",
				Control: ui.TextField{
					ID:          "import:code",
					Value:       a.importCode,
					Placeholder: "FLIT-XXXX-XXXX-…",
					W:           320,
					MaxLen:      64,
					Focus:       true,
					OnChange: func(t string) {
						a.importCode = t
						a.importErr = ""
						a.invalidate()
					},
					OnCommit: func(t string) {
						a.importCode = t
						a.runImportArchive()
					},
				},
			},
		}},
	}
	if a.importErr != "" {
		items = append(items, ui.Para{Text: a.importErr, Small: true})
	}
	items = append(items,
		ui.Space(4),
		ui.HStack{Gap: 12, Items: []ui.Node{
			ui.Button{ID: "import:back", Label: "Back", Glyph: ui.GlyphBack, Disabled: a.importBusy, OnClick: func() {
				a.welcomeStep = 0
				a.importErr = ""
				if a.vaultState == vaultLocked || a.vaultState == vaultMissingData {
					a.page = pageUnlock
				}
				a.invalidate()
			}},
			ui.Group(nil),
			ui.Button{ID: "import:go", Label: goLabel, Glyph: ui.GlyphCheck, Primary: true, Disabled: a.importBusy || strings.TrimSpace(a.importCode) == "", OnClick: a.runImportArchive},
		}},
	)
	return ui.VStack{Gap: 12, Items: items}
}

// --- Unlock / Recovery Page -----------------------------------------------

func (a *App) unlockPage() ui.Node {
	if a.vaultState == vaultMissingData {
		return ui.VStack{Gap: 12, Items: []ui.Node{
			ui.Title("Recovery needed"),
			ui.Para{Text: "Encrypted meetings were found in " + shortenPath(a.dataDir) + ", but the vault key file (vault.json) is missing. To protect your data, flit will not overwrite it.", Muted: true},
			ui.Space(4),
			ui.Card{Gap: 10, Items: []ui.Node{
				ui.Para{Text: "Restore from an encrypted archive (.zip) with your recovery key, or restore vault.json into the data folder and restart flit.", Muted: true},
				ui.HStack{Gap: 8, Items: []ui.Node{
					ui.Button{ID: "unlock:import", Label: "Import from archive…", Glyph: ui.GlyphFolder, Primary: true, Disabled: a.dialogBusy, OnClick: a.chooseImportArchive},
					ui.Button{ID: "unlock:data", Label: "Open data folder", Glyph: ui.GlyphFolder, OnClick: func() { openFolder(a.dataDir) }},
				}},
			}},
		}}
	}

	items := []ui.Node{
		ui.Title("Unlock your meetings"),
		ui.Para{Text: "Windows couldn't unlock your encrypted storage automatically (for example after a Windows reset or copying the data folder from another PC). Enter your FLIT- recovery key to restore access.", Muted: true},
		ui.Space(4),
		ui.Card{Gap: 10, Items: []ui.Node{
			ui.SettingRow{
				Label:  "Recovery key",
				Detail: "Format: FLIT-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX",
				Control: ui.TextField{
					ID:          "unlock:code",
					Value:       a.unlockCode,
					Placeholder: "FLIT-XXXX-XXXX-…",
					W:           320,
					MaxLen:      64,
					Focus:       true,
					OnChange: func(t string) {
						a.unlockCode = t
						a.unlockErr = ""
						a.invalidate()
					},
					OnCommit: func(t string) {
						a.unlockCode = t
						a.runUnlockWithRecovery()
					},
				},
			},
		}},
	}
	if a.unlockErr != "" {
		items = append(items, ui.Para{Text: a.unlockErr, Small: true})
	}
	items = append(items,
		ui.Space(4),
		ui.HStack{Gap: 12, Items: []ui.Node{
			ui.Link{ID: "unlock:import", Glyph: ui.GlyphFolder, Label: "Import from archive…", OnClick: a.chooseImportArchive},
			ui.Group(nil),
			ui.Button{ID: "unlock:go", Label: "Unlock", Glyph: ui.GlyphCheck, Primary: true, Disabled: strings.TrimSpace(a.unlockCode) == "", OnClick: a.runUnlockWithRecovery},
		}},
	)
	return ui.VStack{Gap: 12, Items: items}
}

// --- Settings → Encryption & backup ---------------------------------------

func (a *App) encryptionSettings() []ui.Node {
	exportDetail := "Exports all encrypted meetings, notes, summaries, voiceprints and settings into one .zip file"
	if a.rec != nil {
		exportDetail = "Finish or stop the active recording before exporting an archive"
	} else if a.exportErr != "" {
		exportDetail = a.exportErr
	} else if a.exportMsg != "" {
		exportDetail = a.exportMsg
	}
	exportLabel := "Export archive…"
	if a.exportBusy {
		exportLabel = "Exporting…"
	}

	return []ui.Node{
		ui.Caption("Encryption & backup"),
		ui.Card{Gap: 2, Items: []ui.Node{
			ui.SettingRow{
				Label:  "At-rest encryption",
				Detail: "Active on this PC. Recordings, transcripts, notes, summaries and voiceprints are encrypted.",
			},
			ui.Divider{},
			ui.SettingRow{
				Label:   "Encrypted archive",
				Detail:  exportDetail,
				Control: ui.Button{ID: "set:export", Label: exportLabel, Glyph: ui.GlyphUpdate, Disabled: a.rec != nil || a.exportBusy || a.dialogBusy || a.vault == nil, OnClick: a.runExportArchive},
			},
			ui.Divider{},
			ui.SettingRow{
				Label:   "Recovery key",
				Detail:  "Needed to import an archive on another PC or recover after a Windows reset",
				Control: ui.Button{ID: "set:rotate", Label: "New recovery key…", Glyph: ui.GlyphRefresh, Disabled: a.vault == nil, OnClick: a.openRotateRecoveryModal},
			},
		}},
	}
}

func (a *App) rotateRecoveryPopover() ui.Node {
	code := ""
	if a.pendingRotation != nil {
		code = a.pendingRotation.Code()
	}
	copyLabel := "Copy"
	copyGlyph := ui.GlyphCopy
	if !a.rotateCopiedAt.IsZero() && time.Since(a.rotateCopiedAt) < 2*time.Second {
		copyLabel = "Copied"
		copyGlyph = ui.GlyphCheck
	}
	items := []ui.Node{
		ui.Label{Text: "New recovery key", Large: true},
		ui.Para{Text: "Saving this new key replaces your previous recovery key without re-encrypting your meetings. Keep it somewhere safe.", Muted: true},
		ui.Space(2),
		ui.Label{Text: code, Mono: true, Large: true},
		ui.HStack{Gap: 8, Items: []ui.Node{
			ui.Button{ID: "rotate:copy", Label: copyLabel, Glyph: copyGlyph, OnClick: a.copyRotateKey},
			ui.Button{ID: "rotate:save", Label: "Save to file…", Glyph: ui.GlyphDocument, Disabled: a.dialogBusy, OnClick: a.saveRotateKeyToFile},
		}},
		ui.Toggle{ID: "rotate:saved", Label: "I have saved my new recovery key", On: a.rotateSaved, OnChange: func(on bool) {
			a.rotateSaved = on
			a.invalidate()
		}},
	}
	if a.rotateErr != "" {
		items = append(items, ui.Para{Text: a.rotateErr, Small: true})
	}
	items = append(items,
		ui.Space(4),
		ui.HStack{Gap: 8, Right: true, Items: []ui.Node{
			ui.Button{ID: "rotate:cancel", Label: "Cancel", OnClick: a.closeRotateModal},
			ui.Button{ID: "rotate:commit", Label: "Save new key", Glyph: ui.GlyphCheck, Primary: true, Disabled: !a.rotateSaved, OnClick: a.commitRotateRecovery},
		}},
	)
	return ui.VStack{Gap: 10, Items: items}
}
