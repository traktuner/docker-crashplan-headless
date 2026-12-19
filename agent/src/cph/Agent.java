package cph;

import java.lang.instrument.ClassFileTransformer;
import java.lang.instrument.Instrumentation;
import java.security.ProtectionDomain;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;

/**
 * Java agent loaded into the CrashPlan service by cph-launch.
 *
 * <p>Environment:
 * <ul>
 *   <li>CPH_PATCHES: comma-separated optional watcher patch names, or "none".</li>
 *   <li>CPH_DISABLE_PATCHES: comma-separated default patches to leave out. Only
 *       {@link #DEFAULT_PATCHES} can be named; anything else stops the start.</li>
 * </ul>
 * The restore boundary and archive query patches are required by cphd and are
 * always applied. reduce-resume and block-rollover fix stock engine defects
 * and are always applied too. cloud-no-rolling is on by default.
 *
 * <p>Every enabled patch is checked against the installed engine classes
 * before the engine starts, so a mismatch stops the start instead of halting
 * the engine later, when the class first loads.
 */
public final class Agent {

    static final Set<String> APPLIED = ConcurrentHashMap.newKeySet();
    static volatile List<Patches.Patch> enabled = List.of();

    public static void premain(String agentArgs, Instrumentation inst) {
        // An unknown patch name throws here, and the JVM refuses to start: a
        // typo must not silently run the service unpatched.
        enabled = List.copyOf(resolve(System.getenv("CPH_PATCHES"), System.getenv("CPH_DISABLE_PATCHES")));
        preflight(enabled);
        if (!enabled.isEmpty()) {
            inst.addTransformer(new Transformer(enabled));
        }
        log("agent loaded; patches=" + (enabled.isEmpty() ? "none"
                : enabled.stream().map(Patches.Patch::name).toList()));
    }

    /** Default patches that CPH_DISABLE_PATCHES may leave out. */
    static final Set<String> DEFAULT_PATCHES = Set.of("cloud-no-rolling");

    static boolean required(String name) {
        return name.startsWith("restore-") || name.startsWith("archive-query-")
                || name.startsWith("reduce-resume") || name.equals("block-rollover");
    }

    /** The patches to apply: the optional selection, every required patch and the defaults not disabled. */
    static List<Patches.Patch> resolve(String optional, String disabled) {
        var off = new java.util.HashSet<String>();
        if (disabled != null && !disabled.isBlank() && !disabled.trim().equalsIgnoreCase("none")) {
            for (String raw : disabled.split(",")) {
                String name = raw.trim();
                if (name.isEmpty()) continue;
                if (!DEFAULT_PATCHES.contains(name)) {
                    throw new IllegalArgumentException("CPH_DISABLE_PATCHES: '" + name
                            + "' cannot be disabled; allowed: " + DEFAULT_PATCHES);
                }
                off.add(name);
            }
        }
        var selected = new java.util.ArrayList<>(Patches.select(optional));
        for (var patch : Patches.all().values()) {
            boolean wanted = required(patch.name()) || (DEFAULT_PATCHES.contains(patch.name()) && !off.contains(patch.name()));
            if (wanted && selected.stream().noneMatch(p -> p.name().equals(patch.name()))) selected.add(patch);
        }
        return selected;
    }

    /**
     * Applies every enabled patch to the installed class files once, without
     * defining anything. A patch that does not match throws here, in premain,
     * and the JVM refuses to start.
     */
    static void preflight(List<Patches.Patch> patches) {
        var composed = new java.util.LinkedHashMap<String, byte[]>();
        for (Patches.Patch p : patches) {
            byte[] current = composed.get(p.className());
            if (current == null) {
                try (var in = ClassLoader.getSystemResourceAsStream(p.className() + ".class")) {
                    if (in == null) {
                        throw new IllegalStateException("patch '" + p.name() + "': class not found: " + p.className());
                    }
                    current = in.readAllBytes();
                } catch (java.io.IOException e) {
                    throw new IllegalStateException("patch '" + p.name() + "': cannot read " + p.className(), e);
                }
            }
            composed.put(p.className(), p.apply(current));
        }
        log("preflight ok: " + patches.size() + " patch(es) match " + composed.size() + " class(es)");
    }

    static void log(String msg) {
        System.err.println("[cph-agent] " + msg);
    }

    private static final class Transformer implements ClassFileTransformer {
        private final Map<String, List<Patches.Patch>> byClass = new HashMap<>();

        Transformer(List<Patches.Patch> patches) {
            for (Patches.Patch p : patches) {
                byClass.computeIfAbsent(p.className(), k -> new java.util.ArrayList<>()).add(p);
            }
        }

        @Override
        public byte[] transform(ClassLoader loader, String className, Class<?> redefined,
                                ProtectionDomain pd, byte[] bytes) {
            List<Patches.Patch> patches = byClass.get(className);
            if (patches == null) {
                return null;
            }
            byte[] out = bytes;
            for (Patches.Patch p : patches) {
                try {
                    out = p.apply(out);
                    APPLIED.add(p.name());
                    log("patch applied: " + p.name() + " -> " + className + "." + p.methodName());
                } catch (Throwable t) {
                    // The JVM swallows transformer exceptions. Stop loudly instead of
                    // running a service the user expects to be patched. The premain
                    // preflight makes this unlikely: the class files were checked.
                    log("FATAL: patch " + p.name() + " failed on " + className + ": " + t);
                    Runtime.getRuntime().halt(70);
                }
            }
            return out;
        }
    }

    private Agent() {
    }
}
