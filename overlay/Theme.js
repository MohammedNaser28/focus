.pragma library

var bg = "#16171A";
var text = "#E8E4DB";
var dim = "#8C8B84";
var accent = "#A8B5A0";
var sageDim = "#5C6855";
var danger = "#B07A7A";

var monoFont = "JetBrains Mono";
var arabicFont = "Noto Naskh Arabic";

var gap = 18;
var radius = 10;
var holdMs = 5000;
var hotspotSize = 60;

function clamp(v, lo, hi) {
    return Math.max(lo, Math.min(hi, v));
}

function scaleFor(height) {
    return clamp(height / 1080, 0.55, 1.4);
}

function fmtClock(totalSeconds) {
    var s = Math.max(0, Math.floor(totalSeconds));
    var h = Math.floor(s / 3600);
    var m = Math.floor((s % 3600) / 60);
    var sec = s % 60;
    function pad(n) { return n < 10 ? "0" + n : "" + n; }
    if (h > 0) return h + ":" + pad(m) + ":" + pad(sec);
    return m + ":" + pad(sec);
}
