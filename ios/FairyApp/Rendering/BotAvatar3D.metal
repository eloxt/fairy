#include <metal_stdlib>
using namespace metal;

// 1:1 port of `desktop/bot_avatar_3d.go` V2.17.2 R2 (`botAvatar3DKage`).
// Renders all 14 pure flat-solid 3D Bot shapes with:
// - 100% uniform flat frontCol fill inside body (ZERO lighting, ZERO highlights, ZERO dark rim)
// - True 3D pinhole perspective foreshortening (k_persp = 0.26, denom in [0.72, 1.32])
// - Same-color 3-tap Z-axis rounded volume envelope union (extrude = 0.026 * scale, bevelInset = 0.006 * scale * t^2)
// - Dual local-space vertical pill eyes bound to body totalRoll with 3D spherical perspective shear
//   (Δθ_persp = -atan2(sin(yaw) * tan(pitchUp), 1.0) * eyeShear), 0.174*dUV gaze lead, 6-step bisection
//   SDF inner-contour anti-clip clamp, <=24pt legibility guard, and 3 eye modes (0=pill, 1=smile '^ ^', 2=half-lid)
// - Optional SDF-following outer contour selection ring (gap 2.6pt, stroke 1.5pt)
// - Premultiplied RGBA output.

struct BotAvatarUniforms {
    float shape;
    float restRoll;
    float2 rectSize;
    float pixelScale;
    float eyeShear;    // per-shape multiplier for 3D gaze perspective shear (1.0 default, 1.55 for wedge)
    float _pad1;
    float _pad2;
    float4 bodyPose;   // x: yaw(rad), y: pitch(rad), z: dynamicRoll(rad), w: shapeScale
    float4 bodyXform;  // x: scaleX, y: scaleY, z: floatY(uv), w: dipSize
    float4 eyeAnchor;  // x: offsetX(frac D), y: offsetY(frac D), z: gazeX(-1..1), w: gazeY(-1..1)
    float4 eyeParams;  // x: eyeOpen(0..1.2), y: eyeScaleW, z: eyeScaleH, w: eyeMode(0=pill,1=smile,2=halflid)
    float4 ringParams; // x: ringAlpha, y: ringGapUV, z: ringStrokeUV, w: canvasDip
    float4 frontCol;
    float4 eyeCol;
    float4 ringCol;
};

struct VertexOut {
    float4 position [[position]];
    float2 uv; // [0..1] top-left origin matching screen y-down
};

vertex VertexOut botAvatarVertex(uint vertexID [[vertex_id]]) {
    // Full-screen single triangle covering NDC [-1, 1]
    float2 positions[3] = {
        float2(-1.0, -1.0),
        float2( 3.0, -1.0),
        float2(-1.0,  3.0)
    };
    float2 p = positions[vertexID];
    VertexOut out;
    out.position = float4(p, 0.0, 1.0);
    // Flip Y so uv.y = 0 is top, uv.y = 1 is bottom (exact match with Kage screen space)
    out.uv = float2(p.x * 0.5 + 0.5, 0.5 - p.y * 0.5);
    return out;
}

static inline float2 rot2(float2 p, float a) {
    float c = cos(a);
    float s = sin(a);
    return float2(c * p.x - s * p.y, s * p.x + c * p.y);
}

static inline float smin(float a, float b, float k) {
    float h = clamp(0.5 + 0.5 * (b - a) / k, 0.0, 1.0);
    return mix(b, a, h) - k * h * (1.0 - h);
}

static inline float smax(float a, float b, float k) {
    return -smin(-a, -b, k);
}

static inline float sdCircle(float2 p, float r) {
    return length(p) - r;
}

static inline float sdBox(float2 p, float2 b, float r) {
    float2 q = abs(p) - b;
    return length(max(q, 0.0)) + min(max(q.x, q.y), 0.0) - r;
}

static inline float sdSegment(float2 p, float2 a, float2 b) {
    float2 pa = p - a;
    float2 ba = b - a;
    float h = clamp(dot(pa, ba) / max(dot(ba, ba), 0.0001), 0.0, 1.0);
    return length(pa - ba * h);
}

static inline float sdEqTriangle(float2 p, float r) {
    const float k = 1.7320508;
    p.x = abs(p.x) - r;
    p.y = p.y + r / k;
    if (p.x + k * p.y > 0.0) {
        p = float2(p.x - k * p.y, -k * p.x - p.y) * 0.5;
    }
    p.x -= clamp(p.x, -2.0 * r, 0.0);
    return -length(p) * sign(p.y);
}

static inline float sdUnevenCapsule(float2 p, float r1, float r2, float h) {
    p.x = abs(p.x);
    float b = (r1 - r2) / h;
    float a = sqrt(max(0.0001, 1.0 - b * b));
    float k = dot(p, float2(-b, a));
    if (k < 0.0) {
        return length(p) - r1;
    }
    if (k > a * h) {
        return length(p - float2(0.0, h)) - r2;
    }
    return dot(p, float2(a, b)) - r1;
}

static inline float sdHexagon(float2 p, float r) {
    float2 q = abs(p);
    return max(dot(q, float2(0.8660254, 0.5)), q.y) - r;
}

static inline float sdRhombus(float2 p, float2 b) {
    p = abs(p);
    float2 ba = float2(-b.x, b.y);
    float2 pa = p - float2(b.x, 0.0);
    float h = clamp(dot(pa, ba) / max(dot(ba, ba), 0.0001), 0.0, 1.0);
    float d = length(pa - ba * h);
    float s = sign(p.x * b.y + p.y * b.x - b.x * b.y);
    return d * s;
}

static inline float sdHeartUnit(float2 p) {
    // Plump marshmallow heart calibrated to rotated (-15°) bbox center (V2.17.2)
    float2 r = p + float2(-0.045, -0.057);
    float2 u = float2(abs(r.x) * 0.84, 0.555 - r.y * 0.86);
    if (u.y + u.x > 1.0) {
        return (sqrt(dot(u - float2(0.25, 0.75), u - float2(0.25, 0.75))) - 0.3535534) / 0.85 - 0.085;
    }
    float d1 = dot(u - float2(0.0, 1.0), u - float2(0.0, 1.0));
    float t = max(u.x + u.y, 0.0) * 0.5;
    float d2 = dot(u - float2(t, t), u - float2(t, t));
    float s = sign(u.x - u.y);
    return (sqrt(min(d1, d2)) * s) / 0.85 - 0.085;
}

static inline float sdHouseUnit(float2 p) {
    // Symmetric pentagon calibrated to rotated (-15°) bbox center (V2.17.2)
    float2 r = p + float2(0.012, 0.062);
    float2 q = float2(abs(r.x), r.y);
    float e1 = sdSegment(q, float2(0.0, -0.70), float2(0.72, -0.08));
    float e2 = sdSegment(q, float2(0.72, -0.08), float2(0.62, 0.66));
    float e3 = sdSegment(q, float2(0.62, 0.66), float2(0.0, 0.66));
    float d = min(min(e1, e2), e3);
    float h1 = dot(q - float2(0.0, -0.70), float2(0.6527, -0.7576));
    float h2 = dot(q - float2(0.72, -0.08), float2(0.9910, 0.1339));
    float h3 = q.y - 0.66;
    float inside = max(max(h1, h2), h3);
    if (inside < 0.0) {
        d = -d;
    }
    return d - 0.15;
}

static inline float evalShapeSDF(float2 p, int idx) {
    if (idx == 0) {
        float2 q = float2(p.x / 0.87, p.y / 0.83);
        return (length(q) - 1.0) * 0.85;
    }
    if (idx == 1) {
        // 1: cloud calibrated to rotated (-15°) bbox center (V2.17.2)
        float2 q = p + float2(0.032, 0.014);
        float dTop = sdCircle(q - float2(0.0, -0.18), 0.50);
        float dL = sdCircle(q - float2(-0.46, 0.14), 0.40);
        float dR = sdCircle(q - float2(0.46, 0.14), 0.40);
        float dBot = sdBox(q - float2(0.0, 0.28), float2(0.45, 0.14), 0.14);
        return smin(smin(dTop, smin(dL, dR, 0.16), 0.16), dBot, 0.12);
    }
    if (idx == 2) {
        return sdBox(p, float2(0.52, 0.52), 0.30);
    }
    if (idx == 3) {
        float2 q = abs(p);
        float dBase = sdCircle(p, 0.94);
        float dCut = -sdCircle(q - float2(0.86, 0.86), 0.72);
        return smax(dBase, dCut, 0.15);
    }
    if (idx == 4) {
        float2 q = abs(p);
        float dLobe = sdCircle(q - float2(0.32, 0.32), 0.46);
        float dCenter = sdCircle(p, 0.46);
        return smin(dLobe, dCenter, 0.14);
    }
    if (idx == 5) {
        return sdHeartUnit(p);
    }
    if (idx == 6) {
        float ang = atan2(p.y, p.x) + 1.5707963;
        const float sector = 1.0471976; // 2*pi/6
        float shifted = ang + sector * 0.5;
        float a = shifted - sector * floor(shifted / sector) - sector * 0.5;
        float r = length(p);
        float2 fp = float2(cos(a), sin(a)) * r;
        float dPetal = sdCircle(fp - float2(0.45, 0.0), 0.37);
        float dCenter = sdCircle(p, 0.50);
        return smin(dPetal, dCenter, 0.12);
    }
    if (idx == 7) {
        float2 q = p + float2(0.043, 0.021);
        return sdUnevenCapsule(float2(q.x, 0.18 - q.y), 0.67, 0.17, 0.86);
    }
    if (idx == 8) {
        return sdBox(p, float2(0.28, 0.0), 0.58);
    }
    if (idx == 9) {
        // 9: wedge (onigiri) calibrated to rotated (-15°) bbox center (V2.17.2)
        float2 q = p + float2(0.115, 0.117);
        return sdEqTriangle(float2(q.x, -q.y + 0.18), 0.62) - 0.24;
    }
    if (idx == 10) {
        return sdHouseUnit(p);
    }
    if (idx == 11) {
        float dUp = sdEqTriangle(float2(p.x, -p.y), 0.66) - 0.15;
        float dDn = sdEqTriangle(float2(p.x, p.y), 0.66) - 0.15;
        return smin(dUp, dDn, 0.12);
    }
    if (idx == 12) {
        return sdHexagon(p, 0.68) - 0.18;
    }
    return sdRhombus(p, float2(0.66, 0.76)) - 0.16;
}

static inline float shapeFieldPersp(
    float2 p, int idx, float totalRoll, float scale,
    float sx, float sy, float sinYaw, float cosYaw, float sinPitch, float cosPitch
) {
    const float kPersp = 0.26;
    float z = p.x * sinYaw - p.y * sinPitch;
    float denom = clamp(1.0 - kPersp * z, 0.72, 1.32);
    float2 q = p / denom;
    q.x /= max(cosYaw, 0.78);
    q.y /= max(cosPitch, 0.78);
    q.x /= max(sx, 0.5);
    q.y /= max(sy, 0.5);
    q = rot2(q, -totalRoll);
    float invScale = 1.0 / max(scale, 0.01);
    return evalShapeSDF(q * invScale, idx) * scale * denom;
}

static inline float eyesMaxSignedDist(
    float2 center,
    float halfGap, float totalRoll, float eyeAngle,
    float rL, float hL, float rR, float hR, float safeMargin,
    int idx,
    float scale, float sx, float sy,
    float sinYaw, float cosYaw, float sinPitch, float cosPitch
) {
    float2 pairDir = rot2(float2(1.0, 0.0), totalRoll);
    float2 eyeAxisY = rot2(float2(0.0, 1.0), eyeAngle);
    float2 cL = center - pairDir * halfGap;
    float2 cR = center + pairDir * halfGap;

    float d1 = shapeFieldPersp(cL - eyeAxisY * hL, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rL + safeMargin;
    float d2 = shapeFieldPersp(cL + eyeAxisY * hL, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rL + safeMargin;
    float d3 = shapeFieldPersp(cR - eyeAxisY * hR, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rR + safeMargin;
    float d4 = shapeFieldPersp(cR + eyeAxisY * hR, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + rR + safeMargin;
    return max(max(d1, d2), max(d3, d4));
}

static inline float evalOneEye(float2 p, float halfW, float halfH, float mode, float side) {
    if (mode > 0.5 && mode < 1.5) {
        float span = min(halfW * 1.16, halfH * 0.56);
        float thick = max(halfW * 0.54, 0.016);
        float px = clamp(p.x, -span, span);
        float t = px / max(span, 0.001);
        float arcY = (t * t - 0.38) * halfH * 0.72;
        float dL = sdSegment(p, float2(-span, 0.62 * halfH * 0.72), float2(-span * 0.42, -0.20 * halfH * 0.72));
        float dM = sdSegment(p, float2(-span * 0.42, -0.20 * halfH * 0.72), float2(span * 0.42, -0.20 * halfH * 0.72));
        float dR = sdSegment(p, float2(span * 0.42, -0.20 * halfH * 0.72), float2(span, 0.62 * halfH * 0.72));
        float dArc = min(min(dL, dM), dR);
        float dCurve = length(p - float2(px, arcY));
        return min(dArc, dCurve) - thick;
    }
    float r = min(halfW, halfH);
    float bx = max(halfW - r, 0.0);
    float by = max(halfH - r, 0.0);
    float dPill = sdBox(p, float2(bx, by), r);
    if (mode >= 1.5) {
        float tilt = side * 0.14;
        float lidY = -halfH * 0.02 + p.x * tilt;
        float dLid = lidY - p.y;
        return smax(dPill, dLid, r * 0.35);
    }
    return dPill;
}

fragment float4 botAvatarFragment(VertexOut in [[stage_in]], constant BotAvatarUniforms &u [[buffer(0)]]) {
    float2 rs = max(u.rectSize, float2(1.0, 1.0));
    float pxSize = min(rs.x, rs.y) * max(u.pixelScale, 1.0);
    float aa = 2.0 / max(pxSize, 1.0);

    float2 uv = (in.uv - 0.5) * 2.0;
    uv.y -= u.bodyXform.z;

    int idx = int(u.shape + 0.5);
    float yaw = u.bodyPose.x;
    float pitch = u.bodyPose.y;
    float dynRoll = u.bodyPose.z;
    float scale = u.bodyPose.w;
    float sx = u.bodyXform.x;
    float sy = u.bodyXform.y;
    float dipSize = u.bodyXform.w;
    float totalRoll = u.restRoll + dynRoll;

    float sinYaw = sin(yaw);
    float cosYaw = cos(yaw);
    float sinPitch = sin(pitch);
    float cosPitch = cos(pitch);

    float dFront = shapeFieldPersp(uv, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch);

    // Same-color Z-axis rounded volume envelope union (V2.17.2 R2):
    // 3-tap sweep along (-sinYaw, sinPitch) * 0.026 * scale with 0.006 * scale * t^2 bevel taper.
    float2 extrude = float2(-sinYaw, sinPitch) * (0.026 * scale);
    float dOuter = dFront;
    if (dot(extrude, extrude) > 0.000001 && dFront > -aa * 1.2 && (u.ringParams.x > 0.001 || dFront < 0.22 * scale + aa * 2.0)) {
        for (int i = 1; i <= 3; i++) {
            float t = float(i) / 3.0;
            float bevelInset = (0.006 * scale) * t * t;
            float dt = shapeFieldPersp(uv - extrude * t, idx, totalRoll, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) + bevelInset;
            if (dt < dOuter) {
                dOuter = dt;
            }
        }
    }

    float outerAlpha = smoothstep(aa * 1.10, -aa * 1.10, dOuter);

    // --- Dual local-space vertical pill eyes with 3D spherical perspective shear & 6-step SDF anti-clip clamp (V2.17.2) ---
    float eyeAlpha = 0.0;
    if (outerAlpha > 0.001) {
        float dUV = 1.84 * scale;
        float canvasDip = max(u.ringParams.w, max(dipSize, 1.0));

        float eyeW = 0.112 * dUV;
        if (dipSize <= 24.5) {
            float minEyeWDip = max(2.0, 0.12 * dipSize);
            eyeW = max(eyeW, (minEyeWDip / canvasDip) * 2.0);
        }
        float eyeH = 0.242 * dUV;
        float eyeGap = 0.236 * dUV;

        float gazeX = u.eyeAnchor.z;
        float gazeY = u.eyeAnchor.w;

        float halfGap = 0.5 * eyeGap * max(0.78, cosYaw);
        float absGX = abs(gazeX);
        float absGY = abs(gazeY);

        float nearScaleX = max(0.90, cosYaw * (1.0 + 0.06 * absGX));
        float farScaleX = max(0.78, cosYaw * (1.0 - 0.14 * absGX));
        float leftScaleX = (gazeX < 0.0) ? farScaleX : nearScaleX;
        float rightScaleX = (gazeX < 0.0) ? nearScaleX : farScaleX;

        float pitchScaleY = max(0.84, cosPitch * (1.0 - 0.08 * absGY));
        float nearScaleY = pitchScaleY * (1.0 + 0.03 * absGX);
        float farScaleY = pitchScaleY * (1.0 - 0.04 * absGX);
        float leftScaleY = (gazeX < 0.0) ? farScaleY : nearScaleY;
        float rightScaleY = (gazeX < 0.0) ? nearScaleY : farScaleY;

        float eyeOpen = max(u.eyeParams.x, 0.05);
        float eScaleW = u.eyeParams.y;
        float eScaleH = u.eyeParams.z;
        float eMode = u.eyeParams.w;

        float leftHalfW = 0.5 * eyeW * eScaleW * leftScaleX;
        float rightHalfW = 0.5 * eyeW * eScaleW * rightScaleX;
        float leftHalfH = 0.5 * eyeH * eScaleH * eyeOpen * leftScaleY;
        float rightHalfH = 0.5 * eyeH * eScaleH * eyeOpen * rightScaleY;

        // 3D spherical gaze perspective shear angle: Δθ_persp = -atan(sin(yaw) * tan(pitchUp))
        // Final screen eye axis angle = totalRoll + Δθ_persp (pairLine stays strictly parallel to totalRoll).
        float tanPitch = sinPitch / max(cosPitch, 0.25);
        float shearFactor = max(u.eyeShear, 0.01);
        float perspShear = -atan2(sinYaw * tanPitch, 1.0) * shearFactor;
        float eyeAngle = totalRoll + perspShear;

        // Anchor offset lives in the shape's local coordinate system (rotates with totalRoll).
        float2 localAnchor = float2(u.eyeAnchor.x * sx, u.eyeAnchor.y * sy) * dUV;
        float2 screenAnchor = rot2(localAnchor, totalRoll);

        // Calibrated spherical front-surface gaze lead (tablet LookUpRight targets dx/D ≈ +0.145, dy/D ≈ -0.141).
        float2 desiredLead = float2(gazeX, gazeY) * (0.174 * dUV);

        // Lossless bounding-band early reject
        float eyeBoundR = halfGap + max(leftHalfH, rightHalfH) + max(leftHalfW, rightHalfW) + aa * 2.5 + 0.02;
        if (sdSegment(uv, screenAnchor, screenAnchor + desiredLead) <= eyeBoundR) {
            // 6-step bisection SDF inner-contour safety clamp (0 clipping across all 14 shapes x 9 directions)
            float safeT = 1.0;
            if (dot(desiredLead, desiredLead) > 0.000001) {
                float rL = leftHalfW;
                float hL = max(leftHalfH - leftHalfW, 0.0);
                float rR = rightHalfW;
                float hR = max(rightHalfH - rightHalfW, 0.0);
                float safeMargin = 0.036 * dUV;
                if (eyesMaxSignedDist(screenAnchor + desiredLead, halfGap, totalRoll, eyeAngle, rL, hL, rR, hR, safeMargin, idx, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) > 0.0) {
                    float lo = 0.0;
                    float hi = 1.0;
                    for (int i = 0; i < 6; i++) {
                        float mid = 0.5 * (lo + hi);
                        if (eyesMaxSignedDist(screenAnchor + desiredLead * mid, halfGap, totalRoll, eyeAngle, rL, hL, rR, hR, safeMargin, idx, scale, sx, sy, sinYaw, cosYaw, sinPitch, cosPitch) <= 0.0) {
                            lo = mid;
                        } else {
                            hi = mid;
                        }
                    }
                    safeT = lo;
                }
            }
            float2 eyePairCenter = screenAnchor + desiredLead * safeT;

            // Transform fragment UV into pair local frame rotated by totalRoll (pairLine == totalRoll),
            // then tilt each individual eye's vertical axis by perspShear around its own center.
            float2 ePair = rot2(uv - eyePairCenter, -totalRoll);
            float2 pL = rot2(ePair - float2(-halfGap, 0.0), -perspShear);
            float2 pR = rot2(ePair - float2(halfGap, 0.0), -perspShear);

            float dEyeL = evalOneEye(pL, leftHalfW, leftHalfH, eMode, -1.0);
            float dEyeR = evalOneEye(pR, rightHalfW, rightHalfH, eMode, 1.0);
            float dEyes = min(dEyeL, dEyeR);
            eyeAlpha = smoothstep(aa * 1.05, -aa * 1.05, dEyes) * outerAlpha;
        }
    }

    float3 finalRGB = mix(u.frontCol.rgb, u.eyeCol.rgb, eyeAlpha);
    float finalAlpha = outerAlpha;

    if (u.ringParams.x > 0.001) {
        float ringGap = u.ringParams.y;
        float halfStroke = u.ringParams.z * 0.5;
        float dRing = abs(dOuter - (ringGap + halfStroke)) - halfStroke;
        float rAlpha = smoothstep(aa * 1.1, -aa * 1.1, dRing) * u.ringParams.x * (1.0 - outerAlpha);
        if (rAlpha > 0.001) {
            float outA = finalAlpha + rAlpha * (1.0 - finalAlpha);
            if (outA > 0.0001) {
                finalRGB = (finalRGB * finalAlpha + u.ringCol.rgb * rAlpha * (1.0 - finalAlpha)) / outA;
                finalAlpha = outA;
            }
        }
    }

    return float4(finalRGB * finalAlpha, finalAlpha);
}
