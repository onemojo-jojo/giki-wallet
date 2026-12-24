import { describe, expect, it } from "vitest"
import { extractStudentRegIdFromEmail, normalizePhone } from "./utils"

describe("extractStudentRegIdFromEmail", () => {
    it("extracts reg id for supported student email prefixes", () => {
        expect(extractStudentRegIdFromEmail("u12345@giki.edu.pk")).toBe("12345")
        expect(extractStudentRegIdFromEmail("GCS999@giki.edu.pk")).toBe("999")
    })

    it("returns null for non-matching emails", () => {
        expect(extractStudentRegIdFromEmail("student@example.com")).toBeNull()
        expect(extractStudentRegIdFromEmail("u12345@other.edu")).toBeNull()
    })

    it("trims and lowercases before matching", () => {
        expect(extractStudentRegIdFromEmail("  U77777@GIKI.EDU.PK  ")).toBe("77777")
    })
})

describe("normalizePhone", () => {
    it("strips non-digit characters", () => {
        expect(normalizePhone("+92 (300) 123-4567")).toBe("923001234567")
        expect(normalizePhone("abc")).toBe("")
    })
})