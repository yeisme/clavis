package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/yeisme/clavis/pkg/core/taxonomy"
)

// AssetPocket is a named, local-only collection of capture assets.
type AssetPocket struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Color      string    `json:"color,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	IsArchived bool      `json:"isArchived,omitempty"`
}

// PocketItem is the stable membership edge between a pocket and an asset.
type PocketItem struct {
	PocketID string    `json:"pocketId"`
	AssetID  string    `json:"assetId"`
	AddedAt  time.Time `json:"addedAt"`
}

// CanvasNode is a lightweight persisted board placement. Coordinates are in logical canvas units.
type CanvasNode struct {
	ID        string    `json:"id"`
	AssetID   string    `json:"assetId"`
	X         float64   `json:"x"`
	Y         float64   `json:"y"`
	Width     float64   `json:"width"`
	Height    float64   `json:"height"`
	ZIndex    int       `json:"zIndex"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// AssetLibraryStore owns pocket and board persistence on the shared app DB.
type AssetLibraryStore struct {
	pool        *DBPool
	annotations *AnnotationStore
}

// NewAssetLibraryStore accepts an optional AnnotationStore so UI callers can
// share the same normalized in-memory annotation snapshot used by Omnibox.
func NewAssetLibraryStore(pool *DBPool, annotations ...*AnnotationStore) *AssetLibraryStore {
	s := &AssetLibraryStore{pool: pool}
	if len(annotations) > 0 {
		s.annotations = annotations[0]
	}
	return s
}

func (s *AssetLibraryStore) ensure() error {
	if s == nil || s.pool == nil {
		return fmt.Errorf("asset library store closed")
	}
	return nil
}

// CreatePocket inserts a pocket with a generated ID when needed.
func (s *AssetLibraryStore) CreatePocket(ctx context.Context, pocket AssetPocket) (AssetPocket, error) {
	if err := s.ensure(); err != nil {
		return AssetPocket{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pocket.Name = strings.TrimSpace(pocket.Name)
	if pocket.Name == "" {
		return AssetPocket{}, fmt.Errorf("pocket name is required")
	}
	now := time.Now().UTC()
	if pocket.ID == "" {
		pocket.ID = fmt.Sprintf("pocket-%d", now.UnixNano())
	}
	if pocket.CreatedAt.IsZero() {
		pocket.CreatedAt = now
	}
	pocket.UpdatedAt = now
	_, err := s.pool.ExecWrite(ctx, "asset_pockets.create", `INSERT INTO asset_pockets(id,name,color,created_at_ns,updated_at_ns,is_archived) VALUES(?,?,?,?,?,?)`, pocket.ID, pocket.Name, strings.TrimSpace(pocket.Color), pocket.CreatedAt.UnixNano(), pocket.UpdatedAt.UnixNano(), boolInt(pocket.IsArchived))
	if err != nil {
		return AssetPocket{}, fmt.Errorf("create asset pocket: %w", err)
	}
	return pocket, nil
}

// ListPockets returns active pockets first, ordered for stable UI rendering.
func (s *AssetLibraryStore) ListPockets(ctx context.Context, includeArchived bool) ([]AssetPocket, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	query := `SELECT id,name,color,created_at_ns,updated_at_ns,is_archived FROM asset_pockets`
	if !includeArchived {
		query += ` WHERE is_archived=0`
	}
	query += ` ORDER BY is_archived ASC, updated_at_ns DESC, id ASC`
	rows, err := s.pool.QueryRead(ctx, "asset_pockets.list", query)
	if err != nil {
		return nil, fmt.Errorf("list asset pockets: %w", err)
	}
	out := make([]AssetPocket, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, AssetPocket{ID: str(r, 0), Name: str(r, 1), Color: str(r, 2), CreatedAt: time.Unix(0, int64val(r, 3)).UTC(), UpdatedAt: time.Unix(0, int64val(r, 4)).UTC(), IsArchived: int64val(r, 5) != 0})
	}
	return out, nil
}

// UpdatePocket changes the editable Pocket metadata while preserving its ID.
func (s *AssetLibraryStore) UpdatePocket(ctx context.Context, id, name, color string, archived bool) error {
	if err := s.ensure(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	id, name, color = strings.TrimSpace(id), strings.TrimSpace(name), strings.TrimSpace(color)
	if id == "" || name == "" {
		return fmt.Errorf("pocket ID and name are required")
	}
	_, err := s.pool.ExecWrite(ctx, "asset_pockets.update", `UPDATE asset_pockets SET name=?,color=?,is_archived=?,updated_at_ns=? WHERE id=?`, name, color, boolInt(archived), time.Now().UTC().UnixNano(), id)
	return err
}

// AddToPocket idempotently adds an existing asset to an existing pocket.
func (s *AssetLibraryStore) AddToPocket(ctx context.Context, pocketID, assetID string) error {
	if err := s.ensure(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pocketID, assetID = strings.TrimSpace(pocketID), strings.TrimSpace(assetID)
	if pocketID == "" || assetID == "" {
		return fmt.Errorf("pocket and asset IDs are required")
	}
	check, err := s.pool.QueryRead(ctx, "asset_pockets.check_item", `SELECT (SELECT COUNT(*) FROM asset_pockets WHERE id=?), (SELECT COUNT(*) FROM capture_assets WHERE id=?)`, pocketID, assetID)
	if err != nil || len(check.Values) == 0 || int64val(check.Values[0], 0) == 0 || int64val(check.Values[0], 1) == 0 {
		if err != nil {
			return fmt.Errorf("validate pocket item: %w", err)
		}
		return fmt.Errorf("pocket or asset not found")
	}
	now := time.Now().UTC().UnixNano()
	if _, err := s.pool.ExecWrite(ctx, "asset_pockets.add_item", `INSERT OR IGNORE INTO pocket_items(pocket_id,asset_id,added_at_ns) VALUES(?,?,?)`, pocketID, assetID, now); err != nil {
		return fmt.Errorf("add pocket item: %w", err)
	}
	_, err = s.pool.ExecWrite(ctx, "asset_pockets.touch", `UPDATE asset_pockets SET updated_at_ns=? WHERE id=?`, now, pocketID)
	return err
}

// AddManyToPocket links a batch of assets in one caller-visible operation.
// AddToPocket remains the idempotent primitive so existing databases and
// callers retain the same validation and duplicate semantics.
func (s *AssetLibraryStore) AddManyToPocket(ctx context.Context, pocketID string, assetIDs []string) (int, error) {
	if err := s.ensure(); err != nil {
		return 0, err
	}
	added := 0
	var firstErr error
	for _, assetID := range assetIDs {
		if err := s.AddToPocket(ctx, pocketID, assetID); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		added++
	}
	if firstErr != nil && added == 0 {
		return 0, firstErr
	}
	return added, nil
}

func (s *AssetLibraryStore) RemoveFromPocket(ctx context.Context, pocketID, assetID string) error {
	if err := s.ensure(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := s.pool.ExecWrite(ctx, "asset_pockets.remove_item", `DELETE FROM pocket_items WHERE pocket_id=? AND asset_id=?`, strings.TrimSpace(pocketID), strings.TrimSpace(assetID))
	return err
}

func (s *AssetLibraryStore) ListPocketItems(ctx context.Context, pocketID string, limit int) ([]PocketItem, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.pool.QueryRead(ctx, "asset_pockets.items", `SELECT pocket_id,asset_id,added_at_ns FROM pocket_items WHERE pocket_id=? ORDER BY added_at_ns DESC, asset_id ASC LIMIT ?`, strings.TrimSpace(pocketID), limit)
	if err != nil {
		return nil, err
	}
	out := make([]PocketItem, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, PocketItem{PocketID: str(r, 0), AssetID: str(r, 1), AddedAt: time.Unix(0, int64val(r, 2)).UTC()})
	}
	return out, nil
}

// UpsertCanvasNode persists a node by asset ID, preserving one placement per asset.
func (s *AssetLibraryStore) UpsertCanvasNode(ctx context.Context, node CanvasNode) (CanvasNode, error) {
	if err := s.ensure(); err != nil {
		return CanvasNode{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	node.AssetID = strings.TrimSpace(node.AssetID)
	if node.AssetID == "" {
		return CanvasNode{}, fmt.Errorf("canvas asset ID is required")
	}
	check, err := s.pool.QueryRead(ctx, "canvas_nodes.check_asset", `SELECT 1 FROM capture_assets WHERE id=? LIMIT 1`, node.AssetID)
	if err != nil || len(check.Values) == 0 {
		if err != nil {
			return CanvasNode{}, fmt.Errorf("validate canvas asset: %w", err)
		}
		return CanvasNode{}, fmt.Errorf("canvas asset %q not found", node.AssetID)
	}
	now := time.Now().UTC()
	if node.ID == "" {
		node.ID = fmt.Sprintf("node-%d", now.UnixNano())
	}
	if node.Width <= 0 {
		node.Width = 240
	}
	if node.Height <= 0 {
		node.Height = 180
	}
	if node.State == "" {
		node.State = "visible"
	}
	if node.CreatedAt.IsZero() {
		node.CreatedAt = now
	}
	node.UpdatedAt = now
	_, err = s.pool.ExecWrite(ctx, "canvas_nodes.upsert", `INSERT INTO canvas_nodes(id,asset_id,x,y,width,height,z_index,state,created_at_ns,updated_at_ns) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(asset_id) DO UPDATE SET x=excluded.x,y=excluded.y,width=excluded.width,height=excluded.height,z_index=excluded.z_index,state=excluded.state,updated_at_ns=excluded.updated_at_ns`, node.ID, node.AssetID, node.X, node.Y, node.Width, node.Height, node.ZIndex, node.State, node.CreatedAt.UnixNano(), node.UpdatedAt.UnixNano())
	if err != nil {
		return CanvasNode{}, fmt.Errorf("upsert canvas node: %w", err)
	}
	return node, nil
}

func (s *AssetLibraryStore) ListCanvasNodes(ctx context.Context, state string) ([]CanvasNode, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state = strings.TrimSpace(state)
	query := `SELECT id,asset_id,x,y,width,height,z_index,state,created_at_ns,updated_at_ns FROM canvas_nodes`
	args := []any{}
	if state != "" {
		query += ` WHERE state=?`
		args = append(args, state)
	}
	query += ` ORDER BY z_index ASC, id ASC`
	rows, err := s.pool.QueryRead(ctx, "canvas_nodes.list", query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]CanvasNode, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, CanvasNode{ID: str(r, 0), AssetID: str(r, 1), X: float64val(r, 2), Y: float64val(r, 3), Width: float64val(r, 4), Height: float64val(r, 5), ZIndex: int(int64val(r, 6)), State: str(r, 7), CreatedAt: time.Unix(0, int64val(r, 8)).UTC(), UpdatedAt: time.Unix(0, int64val(r, 9)).UTC()})
	}
	return out, nil
}

// IndexDominantColor computes and stores only the color family and hex value
// as metadata tags. The source image remains at its original local path.
func (s *AssetLibraryStore) IndexDominantColor(ctx context.Context, assetID, filePath string) (DominantColor, error) {
	if err := s.ensure(); err != nil {
		return DominantColor{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	assetID = strings.TrimSpace(assetID)
	if assetID == "" {
		return DominantColor{}, fmt.Errorf("asset ID is required")
	}
	colorSummary, err := ExtractDominantColor(filePath)
	if err != nil {
		return DominantColor{}, err
	}
	rows, err := s.pool.QueryRead(ctx, "capture_assets.color_tags", `SELECT tags_json FROM capture_assets WHERE id=?`, assetID)
	if err != nil {
		return DominantColor{}, err
	}
	if len(rows.Values) == 0 {
		return DominantColor{}, fmt.Errorf("asset %q not found", assetID)
	}
	var tags []string
	_ = json.Unmarshal([]byte(str(rows.Values[0], 0)), &tags)
	filtered := make([]string, 0, len(tags)+2)
	for _, tag := range tags {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(tag)), "color:") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(tag)), "color-hex:") {
			continue
		}
		filtered = append(filtered, tag)
	}
	filtered = append(filtered, "color:"+colorSummary.Family, "color-hex:"+DominantColorHex(colorSummary))
	filtered = sortedColorTags(filtered)
	raw, err := json.Marshal(filtered)
	if err != nil {
		return DominantColor{}, err
	}
	if _, err := s.pool.ExecWrite(ctx, "capture_assets.color_tags", `UPDATE capture_assets SET tags_json=? WHERE id=?`, string(raw), assetID); err != nil {
		return DominantColor{}, err
	}
	return colorSummary, nil
}

// Search parses taxonomy predicates and uses capture_assets_fts for free text/OCR terms.
// Annotation tags and favorites remain metadata-only and are evaluated after the indexed query.
func (s *AssetLibraryStore) Search(ctx context.Context, raw string, limit int) ([]CaptureAsset, error) {
	if err := s.ensure(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 100
	}
	colorFamily, searchRaw := colorFilterAndQuery(raw)
	q := taxonomy.ParseFilterQuery(searchRaw)
	selectSQL := `SELECT DISTINCT ca.id,ca.kind,ca.file_path,ca.thumb_path,ca.mime,ca.width,ca.height,ca.duration_ms,ca.byte_size,ca.pinned,ca.created_at_ns,ca.ocr_text,ca.ocr_status,ca.ocr_engine,ca.ocr_updated_at_ns,ca.tags_json,COALESCE(ea.tags_json,'[]'),COALESCE(ea.custom_title,''),COALESCE(ea.notes,''),COALESCE(ea.is_favorite,0),COALESCE(ap.id,'') FROM capture_assets ca LEFT JOIN entity_annotations ea ON ea.entity_kind='` + AnnotationKindAsset + `' AND ea.entity_key=ca.id LEFT JOIN pocket_items pi ON pi.asset_id=ca.id LEFT JOIN asset_pockets ap ON ap.id=pi.pocket_id`
	where := []string{}
	args := []any{}
	if q.FreeText != "" {
		terms := make([]string, 0, len(strings.Fields(q.FreeText)))
		for _, term := range strings.Fields(q.FreeText) {
			term = strings.Map(func(r rune) rune {
				if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
					return r
				}
				return -1
			}, term)
			if term != "" {
				terms = append(terms, `"`+term+`"`)
			}
		}
		if len(terms) > 0 {
			where = append(where, `ca.rowid IN (SELECT rowid FROM capture_assets_fts WHERE capture_assets_fts MATCH ?)`)
			args = append(args, strings.Join(terms, " AND "))
		}
	}
	if kind := q.Facets["kind"]; kind != "" {
		where = append(where, `lower(ca.kind)=?`)
		args = append(args, kind)
	}
	if pocket := q.Facets["pocket"]; pocket != "" {
		where = append(where, `lower(ap.name)=?`)
		args = append(args, pocket)
	}
	if q.FavoriteOnly {
		where = append(where, `COALESCE(ea.is_favorite,0)<>0`)
	}
	if len(where) > 0 {
		selectSQL += ` WHERE ` + strings.Join(where, ` AND `)
	}
	selectSQL += ` ORDER BY ca.pinned DESC, ca.created_at_ns DESC, ca.id ASC LIMIT ?`
	if colorFamily != "" {
		// Pull a wider deterministic window before applying local color fallback
		// for assets indexed before color metadata was introduced.
		args = append(args, limit*4)
	} else {
		args = append(args, limit)
	}
	rows, err := s.pool.QueryRead(ctx, "capture_assets.search", selectSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("search capture assets: %w", err)
	}
	out := make([]CaptureAsset, 0, len(rows.Values))
	for _, r := range rows.Values {
		asset := captureAssetFromRow(r)
		asset.PocketID = str(r, 20)
		var annTags []string
		_ = json.Unmarshal([]byte(str(r, 16)), &annTags)
		annTags = taxonomy.NormalizeTags(annTags)
		customTitle, notes, favorite := str(r, 17), str(r, 18), int64val(r, 19) != 0
		if s.annotations != nil {
			if ann, ok := s.annotations.Get(AnnotationKindAsset, asset.ID); ok {
				annTags, customTitle, notes, favorite = ann.Tags, ann.CustomTitle, ann.Notes, ann.Favorite
			}
		}
		tags := append(append([]string(nil), asset.Tags...), annTags...)
		if !q.Matches(strings.Join([]string{asset.OCRText, asset.FilePath, customTitle, notes}, " "), tags, favorite, map[string]string{"kind": asset.Kind, "pocket": pocketName(s, ctx, asset.PocketID)}) {
			continue
		}
		if colorFamily != "" && !assetMatchesColorFamily(asset, colorFamily) {
			continue
		}
		out = append(out, asset)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// FilterByColor is the explicit API used by palette/filter controls. It shares
// Search's stable ordering and offline fallback for pre-indexed assets.
func (s *AssetLibraryStore) FilterByColor(ctx context.Context, family string, limit int) ([]CaptureAsset, error) {
	family = strings.TrimSpace(strings.ToLower(family))
	if family == "" {
		return s.Search(ctx, "", limit)
	}
	return s.Search(ctx, "color:"+family, limit)
}

func colorFilterAndQuery(raw string) (string, string) {
	parts := strings.Fields(raw)
	kept := make([]string, 0, len(parts))
	family := ""
	for _, part := range parts {
		lower := strings.ToLower(strings.TrimSpace(part))
		if strings.HasPrefix(lower, "color:") {
			family = strings.TrimSpace(strings.TrimPrefix(lower, "color:"))
			continue
		}
		kept = append(kept, part)
	}
	return family, strings.Join(kept, " ")
}

func assetMatchesColorFamily(asset CaptureAsset, family string) bool {
	for _, tag := range asset.Tags {
		if strings.EqualFold(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tag)), "color:"), family) && strings.HasPrefix(strings.ToLower(strings.TrimSpace(tag)), "color:") {
			return true
		}
	}
	if asset.FilePath == "" {
		return false
	}
	colorSummary, err := ExtractDominantColor(asset.FilePath)
	return err == nil && MatchesColorFamily(colorSummary, family)
}

func pocketName(s *AssetLibraryStore, ctx context.Context, id string) string {
	if id == "" || s == nil || s.pool == nil {
		return ""
	}
	rows, err := s.pool.QueryRead(ctx, "asset_pockets.name", `SELECT name FROM asset_pockets WHERE id=?`, id)
	if err != nil || len(rows.Values) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(str(rows.Values[0], 0)))
}

func float64val(r []any, idx int) float64 {
	if idx < 0 || idx >= len(r) || r[idx] == nil {
		return 0
	}
	var v float64
	if _, err := fmt.Sscan(fmt.Sprint(r[idx]), &v); err != nil {
		return 0
	}
	return v
}
