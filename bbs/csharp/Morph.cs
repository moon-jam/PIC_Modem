// In-between frames for the client: the server sends 5 pictures a second and the client shows
// 10, making each missing one halfway between its neighbours. Each picture becomes a signed
// distance map (how far each pixel is inside a white shape, negative outside); the halfway
// picture is where the average of the two maps is inside. Shapes then move and change
// smoothly instead of jumping. At a cut (most of the picture changes) it just holds.
using System;

namespace ModemBBS
{
    static class Morph
    {
        public static bool[] Between(bool[] a, bool[] b, int w, int h)
        {
            int changed = 0;
            for (int i = 0; i < a.Length; i++) if (a[i] != b[i]) changed++;
            if (changed == 0) return a;
            if (changed > a.Length * 35 / 100) return a;      // a cut: nothing to blend
            int[] sa = Signed(a, w, h), sb = Signed(b, w, h);
            bool[] m = new bool[a.Length];
            for (int i = 0; i < m.Length; i++) {
                int s = sa[i] + sb[i];
                m[i] = s > 0 || s == 0 && a[i];
            }
            return m;
        }

        // inside white: distance to the nearest black; inside black: minus the distance to the nearest white
        static int[] Signed(bool[] f, int w, int h)
        {
            int[] toBlack = Distance(f, w, h, false), toWhite = Distance(f, w, h, true);
            int[] s = new int[f.Length];
            for (int i = 0; i < s.Length; i++) s[i] = f[i] ? toBlack[i] : -toWhite[i];
            return s;
        }

        // chamfer distance (3 across, 4 diagonal) to the nearest pixel of the given colour
        static int[] Distance(bool[] f, int w, int h, bool colour)
        {
            int far = 3 * (w + h);
            int[] d = new int[f.Length];
            for (int i = 0; i < d.Length; i++) d[i] = f[i] == colour ? 0 : far;
            for (int y = 0; y < h; y++)
                for (int x = 0; x < w; x++) {
                    int i = y * w + x, v = d[i];
                    if (x > 0) v = Math.Min(v, d[i - 1] + 3);
                    if (y > 0) {
                        v = Math.Min(v, d[i - w] + 3);
                        if (x > 0) v = Math.Min(v, d[i - w - 1] + 4);
                        if (x < w - 1) v = Math.Min(v, d[i - w + 1] + 4);
                    }
                    d[i] = v;
                }
            for (int y = h - 1; y >= 0; y--)
                for (int x = w - 1; x >= 0; x--) {
                    int i = y * w + x, v = d[i];
                    if (x < w - 1) v = Math.Min(v, d[i + 1] + 3);
                    if (y < h - 1) {
                        v = Math.Min(v, d[i + w] + 3);
                        if (x < w - 1) v = Math.Min(v, d[i + w + 1] + 4);
                        if (x > 0) v = Math.Min(v, d[i + w - 1] + 4);
                    }
                    d[i] = v;
                }
            return d;
        }
    }
}
