package i18n

func init() {
	registerTable(map[string][2]string{
		"assets.library.title":           {"Asset Library", "轻资产库"},
		"assets.library.pockets":         {"Pockets", "口袋"},
		"assets.library.empty":           {"No assets yet", "还没有资产"},
		"assets.library.add_to_pocket":   {"Add to pocket", "加入口袋"},
		"assets.library.search":          {"Search assets", "搜索资产"},
		"assets.library.view.grid":       {"Grid", "网格"},
		"assets.library.view.masonry":    {"Masonry", "瀑布流"},
		"assets.library.view.list":       {"List", "列表"},
		"assets.library.view.canvas":     {"Canvas", "画布"},
		"assets.library.metadata":        {"Metadata", "元数据"},
		"assets.library.density":         {"Density", "密度"},
		"assets.library.ocr_pending":     {"OCR pending", "OCR 处理中"},
		"assets.library.ocr_unavailable": {"Offline OCR unavailable", "离线 OCR 不可用"},
		"assets.library.board":           {"Board", "画布"},
		"assets.library.pin":             {"Pin", "置顶"},
		"assets.library.unpin":           {"Unpin", "取消置顶"},
	})
}
