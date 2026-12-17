package main

// drawing is an icon, in a square of 16 by 16 as the paths of an SVG.
type drawing struct {
	name   string
	shapes []shape
}

// The icons. New ones go at the end: the others keep their characters.
var drawings = []drawing{
	{"folder", []shape{area("M1.5 4.2c0-.9.6-1.5 1.5-1.5h3l1.6 1.6H13c.9 0 1.5.6 1.5 1.5v6c0 .9-.6 1.5-1.5 1.5H3c-.9 0-1.5-.6-1.5-1.5z")}},
	{"bucket", []shape{line(1.3, "M2.5 4.5 3.9 13c.1.6.5 1 1.1 1h6c.6 0 1-.4 1.1-1l1.4-8.5"), ring(1.3, 8, 4.2, 5.5, 1.9)}},
	{"file", []shape{line(1.2, page), line(1.2, corner)}},
	{"text", []shape{line(1.2, page), line(1.2, corner), line(1.1, "M5.2 7.7h5M5.2 9.7h5M5.2 11.7h3")}},
	{"picture", []shape{line(1.2, frame), line(1.2, "M2 11.2l3.3-3.3 2.6 2.6 2.2-2.2 4 4"), dot(10.6, 5.7, 1.1)}},
	{"sound", []shape{line(1.2, "M6 12.2V3.4l6.5-1.2v8.6"), dot(4.4, 12.2, 1.7), dot(10.9, 10.9, 1.7)}},
	{"film", []shape{line(1.2, frame), area("M6.5 5.5l4 2.5-4 2.5z")}},
	{"pack", []shape{line(1.2, "M2 5.2 8 2l6 3.2v5.9L8 14.3l-6-3.2z"), line(1.2, "M2.2 5.3 8 8.4l5.8-3.1"), line(1.2, "M8 8.5v5.6")}},
	{"back", []shape{line(1.5, "M13 8H3.5"), line(1.5, "M7.5 4l-4 4 4 4")}},
	{"forward", []shape{line(1.5, "M3 8h9.5"), line(1.5, "M8.5 4l4 4-4 4")}},
	{"up", []shape{line(1.5, "M8 13V3.5"), line(1.5, "M4 7.5l4-4 4 4")}},
	{"refresh", []shape{line(1.4, "M13 8a5 5 0 1 1-1.6-3.7"), line(1.4, "M13 2v3h-3")}},
	{"upload", []shape{line(1.4, "M8 10.5V2.8"), line(1.4, "M4.8 6 8 2.8 11.2 6"), line(1.4, tray)}},
	{"upload-folder", []shape{line(1.4, "M9 12.8H3c-.9 0-1.5-.6-1.5-1.5V4.2c0-.9.6-1.5 1.5-1.5h3l1.6 1.6H13c.9 0 1.5.6 1.5 1.5V7"), line(1.4, "M12.3 14.2V9.3"), line(1.4, "M10.2 11.3l2.1-2.1 2.1 2.1")}},
	{"download", []shape{line(1.4, "M8 2.5v7.7"), line(1.4, "M4.8 7 8 10.2 11.2 7"), line(1.4, tray)}},
	{"new-folder", []shape{line(1.4, "M8 12.8H3c-.9 0-1.5-.6-1.5-1.5V4.2c0-.9.6-1.5 1.5-1.5h3l1.6 1.6H13c.9 0 1.5.6 1.5 1.5V7"), line(1.4, "M12 9.2v5"), line(1.4, "M9.5 11.7h5")}},
	{"delete", []shape{line(1.3, "M2.5 4.2h11"), line(1.3, "M6 4V2.5h4V4"), line(1.3, "M4 4.2l.6 8.5c0 .5.4.8.8.8h5.2c.4 0 .8-.3.8-.8l.6-8.5"), line(1.2, "M6.7 6.8v4"), line(1.2, "M9.3 6.8v4")}},
	{"details", []shape{ring(1.3, 8, 8, 6, 6), line(1.5, "M8 7.4v3.6"), dot(8, 5, .95)}},
	{"add", []shape{line(1.5, "M8 3v10"), line(1.5, "M3 8h10")}},
	{"more", []shape{dot(3.5, 8, 1.3), dot(8, 8, 1.3), dot(12.5, 8, 1.3)}},
	{"close", []shape{line(1.5, "M4 4l8 8"), line(1.5, "M12 4l-8 8")}},
	{"pause", []shape{line(2.2, "M5.5 3.8v8.4"), line(2.2, "M10.5 3.8v8.4")}},
	{"resume", []shape{area("M5 3.2 12.5 8 5 12.8z")}},
	{"restore", []shape{line(1.4, "M3 8a5 5 0 1 0 1.6-3.7"), line(1.4, "M3 2v3h3"), line(1.4, "M8 5.2V8l2 1.5")}},
	{"unmarked", []shape{line(1.1, box)}},
	{"marked", []shape{area(box), hole(1.5, "M4.9 8.300 7.100 10.500 11.200 5.900")}},
	{"cut", []shape{line(1.2, "M5.3 10.500 12 2.500"), line(1.2, "M10.700 10.500 4 2.500"), ring(1.2, 4.100, 12, 1.700, 1.700), ring(1.2, 11.900, 12, 1.700, 1.700)}},
	{"copy", []shape{line(1.2, "M6 5.500h6.500v8H6z"), line(1.2, "M9.800 3v-.5H3.500v8H4")}},
	{"paste", []shape{line(1.2, "M5.500 3.400H3.300v10.100h9.400V3.400h-2.200"), area("M5.600 1.900h4.800v2.900H5.600z")}},
	{"link", []shape{line(1.3, "M6.300 9.700 9.700 6.300"), line(1.3, "M7.400 4.700l1.500-1.500a2.750 2.750 0 0 1 3.900 3.900l-1.500 1.500"), line(1.3, "M8.600 11.300l-1.500 1.500a2.750 2.750 0 0 1-3.900-3.900l1.500-1.500")}},
	{"weigh", []shape{line(1.2, "M8 2.500v10.600"), line(1.2, "M5.200 13.400h5.600"), line(1.2, "M3 4.500h10"), line(1.1, "M3.200 4.700 1.500 9.200h3.400z"), line(1.1, "M12.800 4.700l-1.700 4.500h3.400z")}},
	{"rename", []shape{line(1.2, "M2.800 13.200l.8-3L10.800 3l2.200 2.200-7.200 7.200z"), line(1.1, "M9.300 4.500l2.200 2.200")}},
	{"headers", []shape{line(1.2, "M2.500 2.500h5l6.200 6.200-5 5-6.200-6.200z"), dot(5.300, 5.300, 1)}},
	{"search", []shape{ring(1.4, 7, 7, 4.300, 4.300), line(1.5, "M10.300 10.300l3.300 3.300")}},
	{"warning", []shape{line(1.3, "M8 2.600 14.200 13.300H1.800z"), line(1.4, "M8 6.700v3"), dot(8, 11.400, .8)}},
	{"done", []shape{line(1.6, "M3 8.600l3.300 3.300L13 5")}},
	{"deleted", []shape{line(1.2, page), line(1.2, corner), line(1.2, "M5.700 7.700l4 4"), line(1.2, "M9.700 7.700l-4 4")}},
	{"store", []shape{line(1.2, "M3 2.700h10v4.200H3z"), line(1.2, "M3 9.100h10v4.200H3z"), dot(5.300, 4.800, .8), dot(5.300, 11.200, .8)}},
	{"change", []shape{line(1.4, "M2.500 5.500h10"), line(1.4, "M9.500 2.500l3 3-3 3"), line(1.4, "M13.500 10.500h-10"), line(1.4, "M6.500 7.500l-3 3 3 3")}},
	{"panel", []shape{line(1.2, frame), area("M9.700 3h3.700c.4 0 .7.3.7.7v8.600c0 .4-.3.7-.7.7H9.700z")}},
}

// What several icons have.
const (
	page   = "M4 1.700h5l3.300 3.300v8.300c0 .6-.4 1-1 1H4c-.6 0-1-.4-1-1V2.700c0-.6.4-1 1-1z"
	corner = "M8.800 1.900v3.300h3.300"
	frame  = "M2.600 2.600h10.800c.6 0 1 .4 1 1v8.800c0 .6-.4 1-1 1H2.600c-.6 0-1-.4-1-1V3.600c0-.6.4-1 1-1z"
	tray   = "M2.500 10.500v2.200c0 .5.3.8.8.8h9.400c.5 0 .8-.3.8-.8v-2.200"
	box    = "M4.300 2.700h7.400c.9 0 1.600.7 1.600 1.600v7.400c0 .9-.7 1.600-1.600 1.600H4.300c-.9 0-1.600-.7-1.600-1.600V4.300c0-.9.7-1.600 1.600-1.600z"
)
