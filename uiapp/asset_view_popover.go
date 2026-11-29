package uiapp

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// AssetViewPopover is the lightweight presentation state shared by Grid,
// Masonry, List, and Canvas. It intentionally owns no data source.
type AssetViewPopover struct {
	Mode          AssetLibraryViewMode
	Density       int
	ShowMetadata  bool
	SelectedAsset string
}

// AssetViewPopover renders the compact view switcher as an independent entry point.
func (a *AppController) AssetViewPopover(c *ui.Context) {
	cfg := a.Config()
	theme := resolveAppearanceTheme(c, cfg.Main.Appearance.Theme)
	c.SetTheme(theme)
	a.renderAssetViewPopover(c, theme, a.assetLibrarySnapshot())
}

func (a *AppController) renderAssetViewPopover(c *ui.Context, theme *ui.Theme, snap AssetLibraryViewState) {
	ui.Column(c).Fill().Gap(space8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(space4).Children(func() {
			q := snap.Query
			input := ui.TextInput(c.Key("asset-library-search"), &q).Search().Placeholder(i18n.T("assets.library.search")).Label(i18n.T("assets.library.search")).Grow(1)
			if input.Changed() && q != snap.Query {
				a.SetAssetLibraryQuery(q)
			}
			for _, mode := range []AssetLibraryViewMode{AssetViewGrid, AssetViewMasonry, AssetViewList, AssetViewCanvas} {
				m := mode
				label := map[AssetLibraryViewMode]string{AssetViewGrid: i18n.T("assets.library.view.grid"), AssetViewMasonry: i18n.T("assets.library.view.masonry"), AssetViewList: i18n.T("assets.library.view.list"), AssetViewCanvas: i18n.T("assets.library.view.canvas")}[m]
				button := ui.Button(c, label).Key("asset-view:"+string(m)).Padding(space4, space6)
				if snap.View == m {
					button.Background(theme.Accent).TextColor(theme.AccentText)
				} else {
					button.Background(theme.Surface).Border(space1, hairline(theme))
				}
				if button.Clicked() {
					a.SetAssetLibraryView(m)
				}
			}
			if ui.Button(c, i18n.T("assets.library.metadata")).Key("asset-metadata").Padding(space4, space6).Clicked() {
				a.ToggleAssetLibraryMetadata()
			}
		})
		ui.Row(c).FillWidth().Wrap().Gap(space2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, i18n.T("assets.library.color_filter")).FontSize(typeMicro).TextColor(theme.TextMuted)
			for _, family := range []string{"", "red", "orange", "yellow", "green", "cyan", "blue", "purple", "pink", "gray", "black", "white"} {
				f := family
				label := f
				if f == "" {
					label = i18n.T("assets.library.color_all")
				}
				button := ui.Button(c, label).Key("asset-color:"+f).Padding(space2, space4)
				if (f == "" && !strings.Contains(snap.Query, "color:")) || strings.Contains(snap.Query, "color:"+f) {
					button.Background(theme.Accent.Alpha(alphaSubtle)).TextColor(accentInk(theme, surfaceBase(theme)))
				} else {
					button.Background(theme.Surface).Border(space1, hairline(theme))
				}
				if button.Clicked() {
					query := snap.Query
					parts := make([]string, 0, len(strings.Fields(query)))
					for _, part := range strings.Fields(query) {
						if !strings.HasPrefix(strings.ToLower(part), "color:") {
							parts = append(parts, part)
						}
					}
					if f != "" {
						parts = append(parts, "color:"+f)
					}
					a.SetAssetLibraryQuery(strings.Join(parts, " "))
				}
			}
		})
		if snap.View == AssetViewCanvas {
			a.renderAssetBoardView(c, theme, snap)
			return
		}
		if len(snap.Assets) == 0 {
			kitCard(c, theme, cardInset, func() {
				ui.Text(c, i18n.T("assets.library.empty")).FontSize(typeLabel).TextColor(theme.TextMuted).Padding(space12, space12)
			})
			return
		}
		ui.Scroll(c).Fill().Children(func() {
			ui.Column(c).FillWidth().Gap(space6).Children(func() {
				for _, asset := range snap.Assets {
					a.renderAssetCard(c, theme, snap, asset)
				}
			})
		})
	})
}

func (a *AppController) renderAssetCard(c *ui.Context, theme *ui.Theme, snap AssetLibraryViewState, asset storage.CaptureAsset) {
	row := ui.ButtonBase(c).Key("asset-card:"+asset.ID).FillWidth().Padding(space8, space8).Radius(radiusRow).FocusRing(false)
	if snap.SelectedAsset == asset.ID {
		row.Background(selectionFill(theme)).Border(space1, selectionEdge(theme))
	} else {
		row.Background(theme.Surface).Border(space1, hairline(theme))
	}
	row.Children(func() {
		ui.Column(c).FillWidth().Gap(space2).Children(func() {
			title := asset.ID
			if asset.FilePath != "" {
				title = asset.FilePath
			}
			ui.Text(c, title).FontSize(typeLabel).FontWeight(600).TextColor(theme.Text).SingleLine()
			if snap.ShowMetadata {
				meta := fmt.Sprintf("%s · %dx%d · %s", asset.Kind, asset.Width, asset.Height, asset.OCRStatus)
				ui.Text(c, meta).FontSize(typeMicro).TextColor(theme.TextMuted).SingleLine()
			}
			if strings.TrimSpace(asset.OCRText) != "" {
				ui.Text(c, asset.OCRText).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			}
			if snap.SelectedPocket != "" {
				if ui.Button(c, i18n.T("assets.library.add_to_pocket")).Key("asset-card-add:"+asset.ID).Padding(space2, space6).Clicked() {
					if err := a.AddAssetToPocket(a.lifeCtx(), snap.SelectedPocket, asset.ID); err != nil {
						a.ShowToastOrHUD(err.Error())
					}
				}
			}
		})
	})
	if row.Clicked() {
		a.uiState.assetLibrary.mu.Lock()
		a.uiState.assetLibrary.selectedAsset = asset.ID
		a.uiState.assetLibrary.mu.Unlock()
	}
}
